<?php

namespace App\Services\Backup;

use App\Models\BackupFull;
use App\Models\BackupPiece;
use App\Models\BackupRestore;
use Illuminate\Process\PendingProcess;
use Illuminate\Support\Facades\Process;
use Throwable;

/**
 * Builds `{backup_root}/{app_id}/restores/{id}.sql.gz` (agent-protocol 8.8).
 *
 * The file is a series of gzip members (header, the dump, one member per piece); `gzip -dc` reads them as one stream.
 */
class RestoreBuilder
{
    public const TIMEZONE = 'Africa/Cairo';

    public function __construct(
        private BackupStorage $storage,
        private BackupStatus $status,
    ) {}

    public function build(BackupRestore $restore): void
    {
        $instance = $restore->instance;
        $tmp = null;

        try {
            $full = BackupFull::query()
                ->where('app_instance_id', $instance->id)
                ->where('kind', BackupFull::KIND_DB)
                ->where('status', BackupFull::COMPLETE)
                ->when($restore->target_at, fn ($q) => $q->where('made_at', '<=', $restore->target_at))
                ->orderByDesc('made_at')
                ->first();

            if ($full === null || $full->path === null || ! is_file($this->storage->absolute($full->path))) {
                throw new \RuntimeException('لا توجد نسخة كاملة لقاعدة البيانات قبل الوقت المطلوب');
            }

            $pieces = BackupPiece::query()
                ->where('app_instance_id', $instance->id)
                ->where('epoch', $full->epoch)
                ->where('binlog_file', '>=', $full->binlog_file)
                ->orderBy('seq')
                ->get();

            if ($pieces->isNotEmpty() && $pieces->first()->binlog_file !== $full->binlog_file) {
                throw new \RuntimeException('القطعة الأولى بعد النسخة الكاملة غير موجودة على الخادم');
            }

            $tmp = $this->storage->tempFile($instance->app_id, 'restore-');
            $this->writeHeader($tmp, $restore, $full, $pieces->count());
            $this->appendFile($tmp, $this->storage->absolute($full->path));

            $stop = $restore->target_at?->clone()->setTimezone(self::TIMEZONE)->format('Y-m-d H:i:s');

            foreach ($pieces as $piece) {
                $this->appendPiece($tmp, $instance->app_id, $piece, $full, $stop);
            }

            $relative = $this->storage->segment($instance->app_id).'/restores/'.$restore->id.'.sql.gz';
            $absolute = $this->storage->absolute($relative);
            $this->storage->ensureDirectory(dirname($absolute));
            rename($tmp, $absolute);
            $tmp = null;

            $restore->forceFill([
                'status' => BackupRestore::READY,
                'backup_full_id' => $full->id,
                'last_seq' => $pieces->last()?->seq,
                'size' => filesize($absolute),
                'sha256' => hash_file('sha256', $absolute),
                'path' => $relative,
                'error' => null,
            ])->save();
        } catch (Throwable $e) {
            $restore->forceFill([
                'status' => BackupRestore::FAILED,
                'error' => mb_substr($e->getMessage(), 0, 1500),
            ])->save();
        } finally {
            if ($tmp !== null) {
                @unlink($tmp);
            }
        }

        $this->status->publish($instance);
    }

    private function writeHeader(string $tmp, BackupRestore $restore, BackupFull $full, int $pieceCount): void
    {
        $instance = $restore->instance;
        $target = $restore->target_at?->clone()->setTimezone(self::TIMEZONE)->format('Y-m-d H:i:s').' ('.self::TIMEZONE.')';

        $header = "-- turbo restore file\n"
            .'-- shop: '.$this->oneLine($instance->app_name).' ('.$this->oneLine($instance->app_id).")\n"
            .'-- target: '.($target === ' ('.self::TIMEZONE.')' ? 'latest' : $target)."\n"
            .'-- full copy: '.$full->id.' made '.$full->made_at->clone()->utc()->format('Y-m-d\TH:i:s\Z')."\n"
            .'-- pieces used: '.$pieceCount."\n";

        file_put_contents($tmp, gzencode($header, 6));
    }

    private function oneLine(string $text): string
    {
        return trim(preg_replace('/[\r\n]+/', ' ', $text) ?? '');
    }

    /** Append a file's bytes (a gzip member) to the output. */
    private function appendFile(string $out, string $source): void
    {
        $in = fopen($source, 'rb');
        $dst = fopen($out, 'ab');

        stream_copy_to_stream($in, $dst);

        fclose($in);
        fclose($dst);
    }

    private function appendPiece(string $out, string $appId, BackupPiece $piece, BackupFull $full, ?string $stop): void
    {
        $source = $this->storage->absolute($piece->path);

        if (! is_file($source)) {
            throw new \RuntimeException("ملف القطعة #{$piece->seq} غير موجود على الخادم");
        }

        $raw = $this->storage->tempFile($appId, 'binlog-');

        try {
            $this->storage->gunzipTo($source, $raw);

            $args = [(string) config('agent.shadow.mariadb_binlog_bin')];

            if ($piece->binlog_file === $full->binlog_file && $full->binlog_pos > 0) {
                $args[] = '--start-position='.$full->binlog_pos;
            }

            if ($stop !== null) {
                $args[] = '--stop-datetime='.$stop;
            }

            $args[] = $raw;

            $result = $this->process()->run(['bash', '-o', 'pipefail', '-c',
                implode(' ', array_map('escapeshellarg', $args)).' | gzip >> '.escapeshellarg($out),
            ]);

            if ($result->failed()) {
                $text = trim($result->errorOutput()) !== '' ? trim($result->errorOutput()) : trim($result->output());

                throw new \RuntimeException("القطعة #{$piece->seq}: ".mb_substr($text !== '' ? $text : 'فشل mariadb-binlog', 0, 1200));
            }
        } finally {
            @unlink($raw);
        }
    }

    private function process(): PendingProcess
    {
        return Process::env(['TZ' => self::TIMEZONE])->timeout(max(60, (int) config('agent.shadow.timeout')));
    }
}
