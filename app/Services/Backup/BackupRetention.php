<?php

namespace App\Services\Backup;

use App\Models\AppInstance;
use App\Models\BackupFull;
use App\Models\BackupPiece;
use App\Models\BackupRestore;
use App\Models\BackupSetting;
use Illuminate\Support\Carbon;

/**
 * Retention (agent-protocol 8.6), run daily by `backup:prune`.
 */
class BackupRetention
{
    public const KEEP_COPIES = 4;

    public const STALE_UPLOAD_HOURS = 48;

    public const RESTORE_DAYS = 3;

    public function __construct(
        private BackupStorage $storage,
        private BackupFullStore $fulls,
        private BackupStatus $status,
    ) {}

    /**
     * @return array{stale_fulls: int, fulls: int, pieces: int, restores: int}
     */
    public function run(?Carbon $now = null): array
    {
        $now ??= Carbon::now();
        $totals = ['stale_fulls' => 0, 'fulls' => 0, 'pieces' => 0, 'restores' => 0];

        foreach (AppInstance::query()->get() as $instance) {
            $result = $this->pruneInstance($instance, $now);

            foreach ($result as $key => $count) {
                $totals[$key] += $count;
            }

            if (array_sum($result) > 0) {
                $this->status->publish($instance);
            }
        }

        $this->removeStaleTemp($now);

        return $totals;
    }

    /**
     * @return array{stale_fulls: int, fulls: int, pieces: int, restores: int}
     */
    public function pruneInstance(AppInstance $instance, Carbon $now): array
    {
        $stale = $this->deleteStaleUploads($instance, $now);
        $restores = $this->deleteOldRestores($instance, $now);
        [$fulls, $pieces] = $this->applyRetention($instance);

        return ['stale_fulls' => $stale, 'fulls' => $fulls, 'pieces' => $pieces, 'restores' => $restores];
    }

    /** An `uploading` copy with no new chunk for 48 h (and any failed copy that old) is deleted. */
    private function deleteStaleUploads(AppInstance $instance, Carbon $now): int
    {
        $cutoff = $now->clone()->subHours(self::STALE_UPLOAD_HOURS);
        $count = 0;

        BackupFull::query()
            ->where('app_instance_id', $instance->id)
            ->whereIn('status', [BackupFull::UPLOADING, BackupFull::FAILED])
            ->get()
            ->each(function (BackupFull $full) use ($cutoff, &$count) {
                $last = $full->last_chunk_at ?? $full->created_at;

                if ($last !== null && $last->lt($cutoff)) {
                    $this->fulls->deleteCopy($full);
                    $this->storage->pruneEmptyDirs($this->fullsDir($full));
                    $count++;
                }
            });

        return $count;
    }

    /** Restore files older than 3 days are deleted; the row stays as history. */
    private function deleteOldRestores(AppInstance $instance, Carbon $now): int
    {
        $count = 0;

        BackupRestore::query()
            ->where('app_instance_id', $instance->id)
            ->whereNotNull('path')
            ->where('created_at', '<', $now->clone()->subDays(self::RESTORE_DAYS))
            ->get()
            ->each(function (BackupRestore $restore) use (&$count) {
                $this->storage->delete($this->storage->absolute((string) $restore->path));
                $restore->forceFill([
                    'path' => null,
                    'status' => $restore->status === BackupRestore::RESTORED ? BackupRestore::RESTORED : BackupRestore::EXPIRED,
                ])->save();
                $count++;
            });

        return $count;
    }

    /**
     * Keep the newest 4 complete copies of each kind, then drop the pieces no kept db copy needs.
     *
     * @return array{0: int, 1: int} [copies deleted, pieces deleted]
     */
    private function applyRetention(AppInstance $instance): array
    {
        $complete = fn (string $kind) => BackupFull::query()
            ->where('app_instance_id', $instance->id)
            ->where('kind', $kind)
            ->where('status', BackupFull::COMPLETE)
            ->orderByDesc('made_at')
            ->orderByDesc('received_at')
            ->get();

        $db = $complete(BackupFull::KIND_DB);

        // Without a complete db copy nothing else is restorable: delete nothing.
        if ($db->isEmpty()) {
            return [0, 0];
        }

        $deletedFulls = 0;

        foreach ([$db, $complete(BackupFull::KIND_FILES)] as $copies) {
            foreach ($copies->slice(self::KEEP_COPIES) as $old) {
                $this->fulls->deleteCopy($old);
                $this->storage->pruneEmptyDirs($this->fullsDir($old));
                $deletedFulls++;
            }
        }

        $keptDb = $db->take(self::KEEP_COPIES);

        return [$deletedFulls, $this->prunePieces($instance, $keptDb)];
    }

    /**
     * @param  \Illuminate\Support\Collection<int, BackupFull>  $keptDb
     */
    private function prunePieces(AppInstance $instance, $keptDb): int
    {
        $currentEpoch = BackupSetting::query()->where('app_instance_id', $instance->id)->value('epoch');
        // The first copy of a new epoch is still on its way: keep that epoch's pieces meanwhile.
        $uploadingEpochs = BackupFull::query()
            ->where('app_instance_id', $instance->id)->where('kind', BackupFull::KIND_DB)->where('status', BackupFull::UPLOADING)
            ->pluck('epoch')->all();

        $oldestFileByEpoch = $keptDb->groupBy('epoch')->map(fn ($copies) => $copies->min('binlog_file'));
        $deleted = 0;

        $epochs = BackupPiece::query()->where('app_instance_id', $instance->id)->distinct()->pluck('epoch');

        foreach ($epochs as $epoch) {
            $query = BackupPiece::query()->where('app_instance_id', $instance->id)->where('epoch', $epoch);

            if ($oldestFileByEpoch->has($epoch)) {
                $query->where('binlog_file', '<', $oldestFileByEpoch->get($epoch));
            } elseif ($epoch === $currentEpoch || in_array($epoch, $uploadingEpochs, true)) {
                continue;
            }

            foreach ($query->get() as $piece) {
                $this->storage->delete($this->storage->absolute($piece->path));
                $piece->delete();
                $deleted++;
            }

            $this->storage->pruneEmptyDirs($this->storage->instanceDir($instance->app_id).'/'.$this->storage->segment((string) $epoch).'/pieces');
        }

        return $deleted;
    }

    private function fullsDir(BackupFull $full): string
    {
        return $this->storage->instanceDir($full->instance->app_id).'/'.$this->storage->segment($full->epoch).'/fulls';
    }

    /** Spool files left in `.tmp` by crashed uploads (older than a day). */
    private function removeStaleTemp(Carbon $now): void
    {
        $root = $this->storage->root();

        foreach (glob($root.'/*/.tmp/*') ?: [] as $file) {
            if (is_file($file) && filemtime($file) < $now->getTimestamp() - 86400) {
                @unlink($file);
            }
        }
    }
}
