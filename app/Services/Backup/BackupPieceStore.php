<?php

namespace App\Services\Backup;

use App\Jobs\ShadowApply;
use App\Models\Agent;
use App\Models\AppInstance;
use App\Models\BackupPiece;
use App\Models\BackupSetting;
use Illuminate\Database\UniqueConstraintViolationException;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\DB;

/**
 * Receives binlog pieces from the agent (agent-protocol 7.5 / 7.6).
 *
 * @phpstan-type Reply array{status: int, body: array<string, mixed>}
 */
class BackupPieceStore
{
    private const CHUNK_BYTES = 1048576;

    private const SAFE_NAME = '/^[A-Za-z0-9._-]+$/';

    public function __construct(private BackupStatus $status) {}

    /**
     * `GET /backup/head`.
     *
     * @return array<string, mixed>
     */
    public function head(AppInstance $instance): array
    {
        $setting = BackupSetting::query()->where('app_instance_id', $instance->id)->first();

        $last = $setting?->epoch === null ? null : BackupPiece::query()
            ->where('app_instance_id', $instance->id)
            ->where('epoch', $setting->epoch)
            ->orderByDesc('seq')
            ->first();

        return [
            'enabled' => (bool) $setting?->enabled,
            'epoch' => $setting?->epoch,
            'interval_minutes' => $setting?->interval_minutes ?? BackupSetting::DEFAULT_INTERVAL,
            'full_every_days' => $setting?->full_every_days ?? BackupSetting::DEFAULT_FULL_EVERY_DAYS,
            'full_hour' => $setting?->full_hour ?? BackupSetting::DEFAULT_FULL_HOUR,
            'last_seq' => $last?->seq ?? 0,
            'last_chain' => $last?->chain ?? '',
            'last_gtid_to' => $last?->gtid_to ?? '',
            'last_verify' => app(BackupVerifier::class)->lastVerifyForHead($instance),
        ];
    }

    /**
     * `PUT /backup/pieces/{seq}`: run the checks of 7.5 in order and store the piece.
     *
     * @param  resource  $body  the raw request body, read once as a stream
     * @param  array<string, string|null>  $headers  keys: epoch, sha256, binlog_file, gtid_from, gtid_to, raw_size, prev_chain
     * @return Reply
     */
    public function receive(Agent $agent, int $seq, array $headers, $body, ?int $declaredLength = null): array
    {
        $instance = $agent->instance;
        $setting = BackupSetting::query()->where('app_instance_id', $instance->id)->first();
        $max = max(1, (int) config('agent.backup_max_piece_mb')) * 1048576;

        // 1. epoch
        $epoch = (string) ($headers['epoch'] ?? '');
        if ($setting === null || $setting->epoch === null || $epoch !== $setting->epoch) {
            return $this->error(409, 'wrong_epoch', ['epoch' => $setting?->epoch]);
        }

        if ($declaredLength !== null && $declaredLength > $max) {
            return $this->error(413, 'too_large', ['max_bytes' => $max]);
        }

        // Stream the body to a temp file next to the final location while hashing it.
        $tmpDir = $this->root().'/'.$this->safeSegment($instance->app_id).'/.tmp';
        $this->ensureDirectory($tmpDir);
        $tmp = tempnam($tmpDir, 'upload-');

        if ($tmp === false) {
            return $this->error(500, 'storage_unavailable');
        }

        try {
            $received = $this->spool($body, $tmp, $max);

            if ($received === null) {
                return $this->error(413, 'too_large', ['max_bytes' => $max]);
            }

            [$sha, $size] = $received;

            // 2. sha
            $claimed = strtolower((string) ($headers['sha256'] ?? ''));
            if (! hash_equals($sha, $claimed)) {
                return $this->error(422, 'sha_mismatch');
            }

            $binlogFile = (string) ($headers['binlog_file'] ?? '');
            $rawSize = $headers['raw_size'] ?? null;
            if (! $this->validHeaders($binlogFile, $headers, $rawSize)) {
                return $this->error(422, 'invalid_headers');
            }

            return $this->commit($instance, $setting, $seq, $headers, $binlogFile, (int) $rawSize, $sha, $size, $tmp);
        } finally {
            if (is_file($tmp)) {
                @unlink($tmp);
            }
        }
    }

    /**
     * @param  array<string, string|null>  $headers
     * @return Reply
     */
    private function commit(AppInstance $instance, BackupSetting $setting, int $seq, array $headers, string $binlogFile, int $rawSize, string $sha, int $size, string $tmp): array
    {
        $stored = null;
        $reply = DB::transaction(function () use ($instance, $setting, $seq, $headers, $binlogFile, $rawSize, $sha, $size, $tmp, &$stored): array {
            // The settings row is the per-instance mutex for concurrent uploads.
            $locked = BackupSetting::query()->lockForUpdate()->findOrFail($setting->id);

            if ($locked->epoch !== $setting->epoch) {
                return $this->error(409, 'wrong_epoch', ['epoch' => $locked->epoch]);
            }

            $pieces = BackupPiece::query()
                ->where('app_instance_id', $instance->id)
                ->where('epoch', $locked->epoch);

            // 3. already stored
            $existing = (clone $pieces)->where('seq', $seq)->first();
            if ($existing) {
                return hash_equals($existing->sha256, $sha)
                    ? ['status' => 200, 'body' => $this->receipt($existing, 'already_stored')]
                    : $this->error(409, 'seq_conflict');
            }

            // 4. next seq
            $previous = (clone $pieces)->orderByDesc('seq')->first();
            $expected = ($previous?->seq ?? 0) + 1;
            if ($seq !== $expected) {
                return $this->error(409, 'unexpected_seq', ['expected_seq' => $expected]);
            }

            // 5. continuity (seq > 1)
            if ($previous !== null) {
                if (($headers['gtid_from'] ?? '') !== $previous->gtid_to) {
                    return $this->error(409, 'gtid_gap');
                }

                if (! hash_equals($previous->chain, (string) ($headers['prev_chain'] ?? ''))) {
                    return $this->error(409, 'chain_mismatch');
                }
            }

            $chain = hash('sha256', ($previous?->chain ?? '').$sha);
            $relative = $this->safeSegment($instance->app_id).'/'.$locked->epoch.'/pieces/'.sprintf('%08d', $seq).'-'.$binlogFile.'.gz';
            $absolute = $this->root().'/'.$relative;

            $this->ensureDirectory(dirname($absolute));

            if (! @rename($tmp, $absolute)) {
                return $this->error(500, 'storage_unavailable');
            }

            try {
                $stored = BackupPiece::create([
                    'app_instance_id' => $instance->id,
                    'epoch' => $locked->epoch,
                    'seq' => $seq,
                    'binlog_file' => $binlogFile,
                    'sha256' => $sha,
                    'chain' => $chain,
                    'gtid_from' => (string) ($headers['gtid_from'] ?? ''),
                    'gtid_to' => (string) ($headers['gtid_to'] ?? ''),
                    'size' => $size,
                    'raw_size' => $rawSize,
                    'path' => $relative,
                    'received_at' => Carbon::now(),
                ]);
            } catch (UniqueConstraintViolationException) {
                @unlink($absolute);

                return $this->error(409, 'unexpected_seq', ['expected_seq' => $expected]);
            }

            return ['status' => 201, 'body' => $this->receipt($stored, 'stored')];
        });

        if ($stored !== null) {
            $this->status->publish($instance);

            // Replay the new piece into the shadow database (only once it has been built).
            if (ShadowDatabase::enabled() && BackupSetting::query()->where('app_instance_id', $instance->id)->whereNotNull('shadow_base_full_id')->exists()) {
                ShadowApply::dispatch($instance->id);
            }
        }

        return $reply;
    }

    /**
     * Copy the stream to $path, hashing as it goes. Null when it exceeds $max bytes.
     *
     * @param  resource  $body
     * @return array{0: string, 1: int}|null [sha256 hex, byte count]
     */
    private function spool($body, string $path, int $max): ?array
    {
        $out = fopen($path, 'wb');
        $ctx = hash_init('sha256');
        $total = 0;

        while (! feof($body)) {
            $chunk = fread($body, self::CHUNK_BYTES);

            if ($chunk === false || $chunk === '') {
                break;
            }

            $total += strlen($chunk);

            if ($total > $max) {
                fclose($out);

                return null;
            }

            hash_update($ctx, $chunk);
            fwrite($out, $chunk);
        }

        fclose($out);

        return [hash_final($ctx), $total];
    }

    /** @param  array<string, string|null>  $headers */
    private function validHeaders(string $binlogFile, array $headers, mixed $rawSize): bool
    {
        // binlog_file ends up in a path: never trust it beyond this whitelist.
        if (strlen($binlogFile) > 128 || preg_match(self::SAFE_NAME, $binlogFile) !== 1 || str_starts_with($binlogFile, '.')) {
            return false;
        }

        foreach (['gtid_from', 'gtid_to'] as $key) {
            if (strlen((string) ($headers[$key] ?? '')) > 512) {
                return false;
            }
        }

        return is_string($rawSize) && ctype_digit($rawSize);
    }

    /** @return array<string, mixed> */
    private function receipt(BackupPiece $piece, string $status): array
    {
        return [
            'seq' => $piece->seq,
            'sha256' => $piece->sha256,
            'chain' => $piece->chain,
            'status' => $status,
            'received_at' => $piece->received_at->clone()->utc()->format('Y-m-d\TH:i:s\Z'),
        ];
    }

    /**
     * @param  array<string, mixed>  $extra
     * @return Reply
     */
    private function error(int $status, string $code, array $extra = []): array
    {
        return ['status' => $status, 'body' => ['error' => $code] + $extra];
    }

    private function root(): string
    {
        return rtrim((string) config('agent.backup_root'), '/\\');
    }

    private function safeSegment(string $name): string
    {
        $safe = preg_replace('/[^A-Za-z0-9._-]/', '_', $name) ?? '_';

        return trim($safe, '.') === '' ? '_' : $safe;
    }

    private function ensureDirectory(string $dir): void
    {
        if (! is_dir($dir) && ! @mkdir($dir, 0750, true) && ! is_dir($dir)) {
            throw new \RuntimeException("Cannot create backup directory {$dir}");
        }
    }
}
