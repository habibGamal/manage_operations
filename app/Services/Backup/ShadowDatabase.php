<?php

namespace App\Services\Backup;

use App\Models\AppInstance;
use App\Models\BackupFull;
use App\Models\BackupPiece;
use App\Models\BackupSetting;
use Illuminate\Process\PendingProcess;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Process;
use Throwable;

/**
 * Keeps a live copy of each shop database on the VPS MariaDB (agent-protocol 8.7).
 *
 * Callers (the jobs) hold the per-instance lock; nothing here locks.
 */
class ShadowDatabase
{
    public const OFF = 'off';

    public const BUILDING = 'building';

    public const IN_SYNC = 'in_sync';

    public const BEHIND = 'behind';

    public const ERROR = 'error';

    public function __construct(
        private BackupStorage $storage,
        private BackupStatus $status,
    ) {}

    /** The feature is on only when a MariaDB user is configured. */
    public static function enabled(): bool
    {
        return (string) config('agent.shadow.username') !== '';
    }

    public static function lockKey(int $instanceId): string
    {
        return 'backup-shadow:'.$instanceId;
    }

    /** `shadow_{app_id}`: lower-cased, anything outside [a-z0-9_] becomes `_`. */
    public static function databaseName(AppInstance $instance): string
    {
        return 'shadow_'.preg_replace('/[^a-z0-9_]/', '_', strtolower($instance->app_id));
    }

    /** The shop database name: `db_name` of the last heartbeat, default turbo_db. */
    public static function sourceName(AppInstance $instance): string
    {
        $name = $instance->agent?->last_status['backup']['db_name'] ?? null;

        return is_string($name) && preg_match('/^[A-Za-z0-9_]{1,64}$/', $name) === 1 ? $name : 'turbo_db';
    }

    /** Mark a rebuild as started so the page shows it before the queue picks the job up. */
    public function markBuilding(AppInstance $instance): void
    {
        $this->save($instance, ['shadow_state' => self::BUILDING, 'shadow_error' => null]);
        $this->status->publish($instance);
    }

    public function fail(AppInstance $instance, string $message): void
    {
        $this->save($instance, ['shadow_state' => self::ERROR, 'shadow_error' => mb_substr(trim($message), 0, 1500)]);
        $this->status->publish($instance);
    }

    /**
     * Drop and recreate the shadow database, import the newest complete db copy, then apply the pieces.
     */
    public function rebuild(AppInstance $instance): void
    {
        $full = BackupFull::query()
            ->where('app_instance_id', $instance->id)
            ->where('kind', BackupFull::KIND_DB)
            ->where('status', BackupFull::COMPLETE)
            ->orderByDesc('made_at')
            ->first();

        if ($full === null || $full->path === null || ! is_file($this->storage->absolute($full->path))) {
            $this->fail($instance, 'لا توجد نسخة كاملة لقاعدة البيانات لبنائها');

            return;
        }

        $this->markBuilding($instance);

        $name = self::databaseName($instance);
        $quoted = '`'.$name.'`';

        $drop = $this->process()->run([
            ...$this->client(),
            '-e', "DROP DATABASE IF EXISTS {$quoted}; CREATE DATABASE {$quoted} CHARACTER SET utf8mb4",
        ]);

        if ($drop->failed()) {
            $this->fail($instance, 'تعذّر إنشاء قاعدة الظل: '.$this->errorText($drop->errorOutput(), $drop->output()));

            return;
        }

        $import = $this->process()->run($this->pipeline(
            'gzip -dc '.escapeshellarg($this->storage->absolute($full->path)).' | '.$this->clientLine().' '.escapeshellarg($name),
        ));

        if ($import->failed()) {
            $this->fail($instance, 'تعذّر استيراد النسخة الكاملة: '.$this->errorText($import->errorOutput(), $import->output()));

            return;
        }

        $first = BackupPiece::query()
            ->where('app_instance_id', $instance->id)
            ->where('epoch', $full->epoch)
            ->where('binlog_file', $full->binlog_file)
            ->orderBy('seq')
            ->first();

        $this->save($instance, [
            'shadow_state' => self::BEHIND,
            'shadow_error' => null,
            'shadow_base_full_id' => $full->id,
            'shadow_next_seq' => $first?->seq,
            'shadow_applied_seq' => null,
            'shadow_applied_gtid' => $full->gtid_pos !== '' ? $full->gtid_pos : null,
            'shadow_applied_at' => null,
            'shadow_built_at' => Carbon::now(),
        ]);

        $this->apply($instance);
    }

    /**
     * Replay every stored piece from `next_seq` on, in order. Stops at the first error.
     */
    public function apply(AppInstance $instance): void
    {
        $setting = BackupSetting::query()->where('app_instance_id', $instance->id)->first();

        if ($setting === null || $setting->shadow_base_full_id === null || $setting->shadow_state === self::BUILDING) {
            return;
        }

        $full = BackupFull::query()->find($setting->shadow_base_full_id);

        if ($full === null) {
            $this->fail($instance, 'النسخة الكاملة التي بُنيت منها قاعدة الظل لم تعد موجودة، أعد البناء');

            return;
        }

        $next = $setting->shadow_next_seq ?? BackupPiece::query()
            ->where('app_instance_id', $instance->id)
            ->where('epoch', $full->epoch)
            ->where('binlog_file', $full->binlog_file)
            ->min('seq');

        if ($next !== null) {
            $pieces = BackupPiece::query()
                ->where('app_instance_id', $instance->id)
                ->where('epoch', $full->epoch)
                ->where('seq', '>=', $next)
                ->orderBy('seq')
                ->get();

            foreach ($pieces as $piece) {
                $error = $this->applyPiece($instance, $full, $piece);

                if ($error !== null) {
                    $this->fail($instance, "القطعة #{$piece->seq}: ".$error);

                    return;
                }

                $this->save($instance, [
                    'shadow_state' => self::BEHIND,
                    'shadow_error' => null,
                    'shadow_next_seq' => $piece->seq + 1,
                    'shadow_applied_seq' => $piece->seq,
                    'shadow_applied_gtid' => $piece->gtid_to,
                    'shadow_applied_at' => Carbon::now(),
                ]);
            }
        }

        // Pieces may have arrived while we worked: the live state is derived again below.
        $this->save($instance, ['shadow_state' => self::IN_SYNC, 'shadow_error' => null]);
        $this->status->publish($instance);
    }

    /**
     * Shadow part of the backup summary.
     *
     * @return array<string, mixed>
     */
    public function summary(AppInstance $instance, ?BackupSetting $setting): array
    {
        $enabled = self::enabled();
        $stored = $setting?->shadow_state ?? self::OFF;
        $waiting = 0;
        $state = $enabled ? $stored : self::OFF;

        if ($enabled && $setting !== null && $setting->shadow_base_full_id !== null && in_array($stored, [self::IN_SYNC, self::BEHIND], true)) {
            $epoch = BackupFull::query()->whereKey($setting->shadow_base_full_id)->value('epoch');

            if ($epoch !== null && $setting->shadow_next_seq !== null) {
                $waiting = BackupPiece::query()
                    ->where('app_instance_id', $instance->id)
                    ->where('epoch', $epoch)
                    ->where('seq', '>=', $setting->shadow_next_seq)
                    ->count();
            }

            $state = $waiting > 0 ? self::BEHIND : self::IN_SYNC;
        }

        return [
            'enabled' => $enabled,
            'state' => $state,
            'database' => self::databaseName($instance),
            'base_full_id' => $setting?->shadow_base_full_id,
            'applied_seq' => $setting?->shadow_applied_seq,
            'applied_gtid' => $setting?->shadow_applied_gtid,
            'applied_at' => $setting?->shadow_applied_at?->toIso8601String(),
            'built_at' => $setting?->shadow_built_at?->toIso8601String(),
            'waiting_pieces' => $waiting,
            'error' => $enabled ? $setting?->shadow_error : null,
        ];
    }

    /** Decompress one piece and replay it. Returns an error text, or null on success. */
    private function applyPiece(AppInstance $instance, BackupFull $full, BackupPiece $piece): ?string
    {
        $source = $this->storage->absolute($piece->path);

        if (! is_file($source)) {
            return 'ملف القطعة غير موجود على الخادم';
        }

        $raw = $this->storage->tempFile($instance->app_id, 'binlog-');

        try {
            try {
                $this->storage->gunzipTo($source, $raw);
            } catch (Throwable $e) {
                return 'تعذّر فك ضغط القطعة: '.$e->getMessage();
            }

            $binlog = [
                config('agent.shadow.mariadb_binlog_bin'),
                '--rewrite-db='.self::sourceName($instance).'->'.self::databaseName($instance),
            ];

            if ($piece->binlog_file === $full->binlog_file && $full->binlog_pos > 0) {
                $binlog[] = '--start-position='.$full->binlog_pos;
            }

            $binlog[] = $raw;

            $result = $this->process()->run($this->pipeline(
                implode(' ', array_map('escapeshellarg', $binlog)).' | '.$this->clientLine().' '.escapeshellarg(self::databaseName($instance)),
            ));

            return $result->failed() ? $this->errorText($result->errorOutput(), $result->output()) : null;
        } finally {
            @unlink($raw);
        }
    }

    /** @param array<string, mixed> $values */
    private function save(AppInstance $instance, array $values): void
    {
        BackupSetting::query()->where('app_instance_id', $instance->id)->update($values + ['updated_at' => Carbon::now()]);
    }

    private function process(): PendingProcess
    {
        $env = [];
        $password = (string) config('agent.shadow.password');

        if ($password !== '') {
            $env['MYSQL_PWD'] = $password;
        }

        return Process::env($env)->timeout(max(60, (int) config('agent.shadow.timeout')));
    }

    /** `bash -o pipefail -c '<line>'`: a failing producer fails the whole pipeline. @return list<string> */
    private function pipeline(string $line): array
    {
        return ['bash', '-o', 'pipefail', '-c', $line];
    }

    /** Client binary and connection flags as a shell-safe string, with the replay session settings. */
    private function clientLine(): string
    {
        return implode(' ', array_map('escapeshellarg', [...$this->client(), '--init-command=SET SESSION sql_log_bin=0']));
    }

    /** @return list<string> */
    private function client(): array
    {
        $shadow = (array) config('agent.shadow');
        $args = [(string) $shadow['mariadb_bin'], '--user='.$shadow['username']];

        if (! empty($shadow['socket'])) {
            $args[] = '--socket='.$shadow['socket'];
        } else {
            $args[] = '--host='.$shadow['host'];
            $args[] = '--port='.$shadow['port'];
        }

        return $args;
    }

    private function errorText(string $stderr, string $stdout): string
    {
        $text = trim($stderr) !== '' ? $stderr : $stdout;

        return mb_substr(trim($text) !== '' ? trim($text) : 'فشل التنفيذ دون رسالة', 0, 1200);
    }
}
