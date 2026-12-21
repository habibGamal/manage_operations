<?php

namespace App\Services\Backup;

use App\Jobs\ShadowRebuild;
use App\Models\Agent;
use App\Models\BackupFull;
use App\Models\BackupSetting;
use Illuminate\Database\UniqueConstraintViolationException;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\Validator;

/**
 * Receives full copies in resumable chunks (agent-protocol 8.4).
 *
 * @phpstan-type Reply array{status: int, body: array<string, mixed>}
 */
class BackupFullStore
{
    private const SAFE_NAME = '/^[A-Za-z0-9._-]+$/';

    public function __construct(
        private BackupStorage $storage,
        private BackupStatus $status,
    ) {}

    /**
     * `POST /backup/fulls`
     *
     * @param  array<string, mixed>  $input
     * @return Reply
     */
    public function create(Agent $agent, array $input): array
    {
        $instance = $agent->instance;
        $validator = Validator::make($input, [
            'epoch' => ['required', 'string', 'max:64'],
            'kind' => ['required', 'in:'.implode(',', BackupFull::KINDS)],
            'size' => ['required', 'integer', 'min:1'],
            'sha256' => ['required', 'string', 'regex:/^[A-Fa-f0-9]{64}$/'],
            'chunk_size' => ['required', 'integer', 'min:1'],
            'chunks' => ['required', 'integer', 'min:1'],
            'raw_size' => ['nullable', 'integer', 'min:0'],
            'binlog_file' => ['nullable', 'string', 'max:128'],
            'binlog_pos' => ['nullable', 'integer', 'min:0'],
            'gtid_pos' => ['nullable', 'string', 'max:512'],
            'db_charset' => ['nullable', 'string', 'regex:/^[a-z0-9_]{1,64}$/'],
            'db_collation' => ['nullable', 'string', 'regex:/^[a-z0-9_]{1,64}$/'],
            'made_at' => ['required', 'date'],
        ]);

        $failed = $validator->fails()
            || (int) $input['chunks'] !== (int) ceil($input['size'] / max(1, (int) $input['chunk_size']))
            || (int) $input['chunk_size'] > $this->maxChunk();

        $binlogFile = (string) ($input['binlog_file'] ?? '');
        if (! $failed && $binlogFile !== '' && (preg_match(self::SAFE_NAME, $binlogFile) !== 1 || str_starts_with($binlogFile, '.'))) {
            $failed = true;
        }

        if ($failed) {
            return $this->error(422, 'invalid_request', ['fields' => array_keys($validator->errors()->messages())]);
        }

        $setting = BackupSetting::query()->where('app_instance_id', $instance->id)->first();

        if ($setting === null || $setting->epoch === null || (string) $input['epoch'] !== $setting->epoch) {
            return $this->error(409, 'wrong_epoch', ['epoch' => $setting?->epoch]);
        }

        if ((int) $input['size'] > max(1, (int) config('agent.backup_max_full_mb')) * 1048576) {
            return $this->error(413, 'too_large');
        }

        $sha = strtolower((string) $input['sha256']);
        $known = BackupFull::query()
            ->where('app_instance_id', $instance->id)
            ->where('epoch', $setting->epoch)
            ->where('kind', $input['kind'])
            ->where('sha256', $sha)
            ->first();

        if ($known?->status === BackupFull::FAILED) {
            // A copy whose whole-file sha did not verify is dead: start over with a clean slate.
            $this->deleteCopy($known);
            $known = null;
        }

        if ($known !== null) {
            return ['status' => 200, 'body' => $this->copyBody($known)];
        }

        try {
            $full = BackupFull::create([
                'app_instance_id' => $instance->id,
                'epoch' => $setting->epoch,
                'kind' => $input['kind'],
                'status' => BackupFull::UPLOADING,
                'size' => (int) $input['size'],
                'sha256' => $sha,
                'chunk_size' => (int) $input['chunk_size'],
                'chunks' => (int) $input['chunks'],
                'raw_size' => (int) ($input['raw_size'] ?? 0),
                'binlog_file' => $binlogFile,
                'binlog_pos' => (int) ($input['binlog_pos'] ?? 0),
                'gtid_pos' => (string) ($input['gtid_pos'] ?? ''),
                'db_charset' => ($input['db_charset'] ?? '') !== '' ? $input['db_charset'] : null,
                'db_collation' => ($input['db_collation'] ?? '') !== '' ? $input['db_collation'] : null,
                'made_at' => Carbon::parse((string) $input['made_at'])->utc(),
                'last_chunk_at' => Carbon::now(),
            ]);
        } catch (UniqueConstraintViolationException) {
            $full = BackupFull::query()
                ->where('app_instance_id', $instance->id)->where('epoch', $setting->epoch)
                ->where('kind', $input['kind'])->where('sha256', $sha)->firstOrFail();

            return ['status' => 200, 'body' => $this->copyBody($full)];
        }

        $this->status->publish($instance);

        return ['status' => 201, 'body' => $this->copyBody($full)];
    }

    /**
     * `PUT /backup/fulls/{id}/chunks/{n}`
     *
     * @param  resource  $body
     * @return Reply
     */
    public function putChunk(Agent $agent, string $id, int $n, ?string $claimedSha, $body, ?int $declaredLength): array
    {
        $full = $this->find($agent, $id);

        if ($full === null) {
            return $this->error(404, 'not_found');
        }

        if ($full->status === BackupFull::FAILED) {
            return $this->error(409, 'copy_failed');
        }

        if ($n < 0 || $n >= $full->chunks) {
            return $this->error(422, 'bad_chunk_index', ['chunks' => $full->chunks]);
        }

        $expected = $n < $full->chunks - 1 ? $full->chunk_size : $full->size - ($full->chunks - 1) * $full->chunk_size;

        if ($declaredLength !== null && $declaredLength !== $expected) {
            return $this->error(422, 'bad_chunk_size', ['expected_bytes' => $expected]);
        }

        $tmp = $this->storage->tempFile($full->instance->app_id, 'chunk-');

        try {
            $received = $this->storage->spool($body, $tmp, $expected);

            if ($received === null || $received[1] !== $expected) {
                return $this->error(422, 'bad_chunk_size', ['expected_bytes' => $expected]);
            }

            if (! hash_equals($received[0], strtolower((string) $claimedSha))) {
                return $this->error(422, 'sha_mismatch');
            }

            if ($full->isComplete()) {
                // The chunks were already joined and deleted; the copy has everything.
                return ['status' => 200, 'body' => ['n' => $n, 'status' => 'already_stored']];
            }

            $path = $this->chunkDir($full).'/'.sprintf('%06d', $n);

            if (is_file($path)) {
                return hash_file('sha256', $path) === $received[0]
                    ? ['status' => 200, 'body' => ['n' => $n, 'status' => 'already_stored']]
                    : $this->error(409, 'chunk_conflict');
            }

            $this->storage->ensureDirectory(dirname($path));

            if (! @rename($tmp, $path)) {
                return $this->error(500, 'storage_unavailable');
            }
        } finally {
            if (is_file($tmp)) {
                @unlink($tmp);
            }
        }

        $full->forceFill([
            'chunks_received' => count($this->receivedChunks($full)),
            'last_chunk_at' => Carbon::now(),
        ])->save();

        $this->status->publish($full->instance);

        return ['status' => 200, 'body' => ['n' => $n, 'status' => 'stored']];
    }

    /**
     * `POST /backup/fulls/{id}/complete`
     *
     * @return Reply
     */
    public function complete(Agent $agent, string $id): array
    {
        $full = $this->find($agent, $id);

        if ($full === null) {
            return $this->error(404, 'not_found');
        }

        $lock = Cache::lock('backup-full-complete:'.$full->id, 900);

        if (! $lock->block(30)) {
            return $this->error(409, 'busy');
        }

        try {
            $full->refresh();

            if ($full->isComplete()) {
                return ['status' => 200, 'body' => $this->completeBody($full)];
            }

            if ($full->status === BackupFull::FAILED) {
                return $this->error(409, 'copy_failed');
            }

            $have = $this->receivedChunks($full);
            $missing = array_values(array_diff(range(0, $full->chunks - 1), $have));

            if ($missing !== []) {
                return $this->error(409, 'missing_chunks', ['missing' => $missing]);
            }

            $joined = $this->join($full);

            if ($joined === null) {
                $this->storage->delete(dirname($this->chunkDir($full)));
                $full->forceFill(['status' => BackupFull::FAILED, 'path' => null, 'chunks_received' => 0])->save();
                $this->status->publish($full->instance);

                return $this->error(422, 'sha_mismatch');
            }

            $full->forceFill([
                'status' => BackupFull::COMPLETE,
                'path' => $joined,
                'received_at' => Carbon::now(),
                'chunks_received' => $full->chunks,
            ])->save();

            $this->storage->delete(dirname($this->chunkDir($full)));
        } finally {
            $lock->release();
        }

        $this->status->publish($full->instance);

        if ($full->kind === BackupFull::KIND_DB && ShadowDatabase::enabled()) {
            ShadowRebuild::dispatch($full->app_instance_id);
        }

        return ['status' => 200, 'body' => $this->completeBody($full)];
    }

    /**
     * `GET /backup/fulls/{id}`
     *
     * @return Reply
     */
    public function show(Agent $agent, string $id): array
    {
        $full = $this->find($agent, $id);

        return $full === null ? $this->error(404, 'not_found') : ['status' => 200, 'body' => $this->copyBody($full) + ['kind' => $full->kind]];
    }

    /** Delete a copy's row and files. */
    public function deleteCopy(BackupFull $full): void
    {
        $this->storage->delete(dirname($this->chunkDir($full)));

        if ($full->path !== null) {
            $this->storage->delete($this->storage->absolute($full->path));
        }

        $full->delete();
    }

    public function chunkDir(BackupFull $full): string
    {
        return $this->storage->instanceDir($full->instance->app_id).'/'.$this->storage->segment($full->epoch).'/fulls/'.$full->id.'/chunks';
    }

    /** @return list<int> chunk numbers on disk */
    public function receivedChunks(BackupFull $full): array
    {
        if ($full->isComplete()) {
            return range(0, $full->chunks - 1);
        }

        $dir = $this->chunkDir($full);
        $have = [];

        foreach (is_dir($dir) ? (scandir($dir) ?: []) : [] as $name) {
            if (ctype_digit($name)) {
                $have[] = (int) $name;
            }
        }

        sort($have);

        return $have;
    }

    private function find(Agent $agent, string $id): ?BackupFull
    {
        return BackupFull::query()->where('app_instance_id', $agent->app_instance_id)->whereKey($id)->first();
    }

    /**
     * Join the chunks into the final file and verify the whole sha. Relative path, or null on mismatch.
     */
    private function join(BackupFull $full): ?string
    {
        $instance = $full->instance;
        $ext = $full->kind === BackupFull::KIND_DB ? 'sql.gz' : 'tar.gz';
        $relative = $this->storage->segment($instance->app_id).'/'.$this->storage->segment($full->epoch).'/fulls/'
            .$full->made_at->clone()->utc()->format('Ymd-His').'-'.$full->kind.'-'.$full->id.'.'.$ext;
        $absolute = $this->storage->absolute($relative);
        $this->storage->ensureDirectory(dirname($absolute));

        $partial = $absolute.'.partial';
        $out = fopen($partial, 'wb');
        $ctx = hash_init('sha256');
        $total = 0;

        for ($n = 0; $n < $full->chunks; $n++) {
            $in = fopen($this->chunkDir($full).'/'.sprintf('%06d', $n), 'rb');

            while (! feof($in)) {
                $data = fread($in, 1048576);

                if ($data === false || $data === '') {
                    break;
                }

                hash_update($ctx, $data);
                fwrite($out, $data);
                $total += strlen($data);
            }

            fclose($in);
        }

        fclose($out);

        if ($total !== $full->size || ! hash_equals(hash_final($ctx), $full->sha256)) {
            @unlink($partial);

            return null;
        }

        rename($partial, $absolute);

        return $relative;
    }

    /** @return array<string, mixed> */
    private function copyBody(BackupFull $full): array
    {
        return [
            'id' => $full->id,
            'status' => $full->status === BackupFull::COMPLETE ? 'complete' : $full->status,
            'received_chunks' => $this->receivedChunks($full),
        ];
    }

    /** @return array<string, mixed> */
    private function completeBody(BackupFull $full): array
    {
        return [
            'id' => $full->id,
            'status' => 'complete',
            'sha256' => $full->sha256,
            'received_at' => $full->received_at?->clone()->utc()->format('Y-m-d\TH:i:s\Z'),
        ];
    }

    private function maxChunk(): int
    {
        return max(1, (int) config('agent.backup_max_chunk_mb')) * 1048576;
    }

    /**
     * @param  array<string, mixed>  $extra
     * @return Reply
     */
    private function error(int $status, string $code, array $extra = []): array
    {
        return ['status' => $status, 'body' => ['error' => $code] + $extra];
    }
}
