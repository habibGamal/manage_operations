<?php

namespace App\Services\Backup;

use App\Models\AppInstance;
use App\Models\BackupFull;
use App\Models\BackupPiece;
use App\Models\BackupSetting;
use App\Models\BackupVerification;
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

        // A check cannot be compared against a broken shadow (agent-protocol 9.1).
        BackupVerification::query()
            ->where('app_instance_id', $instance->id)
            ->where('status', BackupVerification::WAITING)
            ->update([
                'status' => BackupVerification::ERROR,
                'error' => 'قاعدة الظل في حالة خطأ: '.mb_substr(trim($message), 0, 600),
                'checked_at' => Carbon::now(),
                'updated_at' => Carbon::now(),
            ]);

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
            '-e', "DROP DATABASE IF EXISTS {$quoted}; CREATE DATABASE {$quoted} ".self::databaseDefaults($full),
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

        app(BackupVerifier::class)->expireStale($instance);
        $waiting = $this->waitingVerifications($instance);

        if ($next !== null) {
            $pieces = BackupPiece::query()
                ->where('app_instance_id', $instance->id)
                ->where('epoch', $full->epoch)
                ->where('seq', '>=', $next)
                ->orderBy('seq')
                ->get();

            foreach ($pieces as $piece) {
                // The comparison of a nightly check happens exactly here: before the piece that starts at
                // its snapshot_file is applied, under the lock the caller holds (agent-protocol 9.1).
                if ($waiting !== []) {
                    $waiting = $this->settleVerifications($instance, $setting, $full, $piece->seq, $waiting);
                }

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

                $next = $piece->seq + 1;
            }
        }

        // The piece that starts at the snapshot may not be stored yet while everything before it is applied.
        if ($waiting !== []) {
            $this->settleVerifications($instance, $setting, $full, $next ?? 0, $waiting);
        }

        // Pieces may have arrived while we worked: the live state is derived again below.
        $this->save($instance, ['shadow_state' => self::IN_SYNC, 'shadow_error' => null]);
        $this->status->publish($instance);
    }

    /** @return list<BackupVerification> */
    private function waitingVerifications(AppInstance $instance): array
    {
        return BackupVerification::query()
            ->where('app_instance_id', $instance->id)
            ->where('status', BackupVerification::WAITING)
            ->orderBy('id')
            ->get()
            ->all();
    }

    /**
     * Decide for every waiting check whether the shadow is exactly at its snapshot ($nextSeq = the first
     * piece NOT applied yet) and compare when it is. Returns the checks that keep waiting.
     *
     * @param  list<BackupVerification>  $waiting
     * @return list<BackupVerification>
     */
    private function settleVerifications(AppInstance $instance, BackupSetting $setting, BackupFull $full, int $nextSeq, array $waiting): array
    {
        /** @var array<string, int> $files binlog_file => seq of the pieces stored in the base copy's epoch */
        $files = BackupPiece::query()
            ->where('app_instance_id', $instance->id)
            ->where('epoch', $full->epoch)
            ->pluck('seq', 'binlog_file')
            ->all();

        $remaining = [];

        foreach ($waiting as $check) {
            $file = $check->snapshot_file;

            if ($check->epoch !== $setting->epoch) {
                $this->finishVerification($instance, $check, error: 'تغيّرت حقبة النسخ الاحتياطي بعد أخذ لقطة الفحص');
            } elseif ($check->epoch !== $full->epoch) {
                $remaining[] = $check; // the shadow still follows an older epoch: a new base copy is coming
            } elseif (self::compareBinlogFiles($file, $full->binlog_file) < 0) {
                $this->finishVerification($instance, $check, error: 'لقطة الفحص أقدم من النسخة الكاملة التي بُنيت منها قاعدة الظل');
            } elseif (isset($files[$file]) && $files[$file] < $nextSeq) {
                $this->finishVerification($instance, $check, error: 'تجاوزت قاعدة الظل نقطة الفحص قبل أن تتم المقارنة');
            } elseif ($file === $full->binlog_file || $this->previousFileApplied($file, $files, $nextSeq)) {
                $this->runComparison($instance, $check);
            } else {
                $remaining[] = $check; // the piece before the snapshot is missing or not applied yet
            }
        }

        return $remaining;
    }

    /** Is the piece of the binlog file just before $file stored and already applied? */
    private function previousFileApplied(string $file, array $files, int $nextSeq): bool
    {
        if (preg_match('/^(.*?)(\d+)$/', $file, $m) !== 1 || (int) $m[2] === 0) {
            return false;
        }

        $previous = $m[1].str_pad((string) ((int) $m[2] - 1), strlen($m[2]), '0', STR_PAD_LEFT);

        return isset($files[$previous]) && $files[$previous] < $nextSeq;
    }

    /** Order two binlog file names by their number when they share a prefix, else as strings. */
    public static function compareBinlogFiles(string $a, string $b): int
    {
        if (preg_match('/^(.*?)(\d+)$/', $a, $x) === 1 && preg_match('/^(.*?)(\d+)$/', $b, $y) === 1 && $x[1] === $y[1]) {
            return (int) $x[2] <=> (int) $y[2];
        }

        return strcmp($a, $b);
    }

    /** @param ?list<array<string, mixed>> $differing */
    private function finishVerification(AppInstance $instance, BackupVerification $check, ?string $error = null, ?array $differing = null): void
    {
        $check->update([
            'status' => $error !== null ? BackupVerification::ERROR : ($differing === [] ? BackupVerification::MATCH : BackupVerification::MISMATCH),
            'error' => $error !== null ? mb_substr($error, 0, 1500) : null,
            'differing' => $differing,
            'checked_at' => Carbon::now(),
        ]);

        $this->status->publish($instance);
    }

    private function runComparison(AppInstance $instance, BackupVerification $check): void
    {
        try {
            $shadow = $this->fingerprints($instance);
        } catch (Throwable $e) {
            $this->finishVerification($instance, $check, error: 'تعذّر حساب بصمات قاعدة الظل: '.$e->getMessage());

            return;
        }

        $this->finishVerification($instance, $check, differing: TableFingerprint::compare($check->shop_result ?? [], $shadow));
    }

    /**
     * The same per-table fingerprints the agent computes on the shop (see TableFingerprint), over the shadow
     * database, inside ONE consistent-snapshot transaction.
     *
     * @return array<string, array{rows: int, crc: int}>
     */
    public function fingerprints(AppInstance $instance): array
    {
        $database = self::databaseName($instance);

        $listing = $this->process()->input(
            'SELECT t.TABLE_NAME, c.COLUMN_NAME, c.DATA_TYPE FROM information_schema.TABLES t '
            .'JOIN information_schema.COLUMNS c ON c.TABLE_SCHEMA = t.TABLE_SCHEMA AND c.TABLE_NAME = t.TABLE_NAME '
            ."WHERE t.TABLE_SCHEMA = '{$database}' AND t.TABLE_TYPE = 'BASE TABLE' "
            .'ORDER BY t.TABLE_NAME, c.ORDINAL_POSITION;'
        )->run([...$this->client(), '--batch', '--skip-column-names']);

        if ($listing->failed()) {
            throw new \RuntimeException($this->errorText($listing->errorOutput(), $listing->output()));
        }

        /** @var array<string, list<array{0: string, 1: string}>> $tables */
        $tables = [];

        foreach (preg_split('/\r?\n/', trim($listing->output())) ?: [] as $line) {
            $cells = explode("\t", $line);

            if (count($cells) === 3 && $cells[0] !== '') {
                $tables[$cells[0]][] = [$cells[1], $cells[2]];
            }
        }

        ksort($tables, SORT_STRING);

        if ($tables === []) {
            return [];
        }

        $names = array_keys($tables);
        // The same session rules on every machine: backslash escapes on (the NULL marker is `\N`), UTC for TIMESTAMP columns.
        $script = "SET SESSION sql_mode = REPLACE(@@sql_mode, 'NO_BACKSLASH_ESCAPES', '');\n"
            ."SET SESSION time_zone = '+00:00';\n"
            ."START TRANSACTION WITH CONSISTENT SNAPSHOT;\n";

        foreach ($names as $index => $name) {
            $script .= TableFingerprint::select($name, $tables[$name], $database, $index).";\n";
        }

        $script .= "COMMIT;\n";

        $result = $this->process()->input($script)->run([...$this->client(), '--batch', '--skip-column-names']);

        if ($result->failed()) {
            throw new \RuntimeException($this->errorText($result->errorOutput(), $result->output()));
        }

        $fingerprints = [];

        foreach (preg_split('/\r?\n/', trim($result->output())) ?: [] as $line) {
            $cells = explode("\t", $line);

            if (count($cells) === 3 && ctype_digit($cells[0]) && isset($names[(int) $cells[0]])) {
                $fingerprints[$names[(int) $cells[0]]] = ['rows' => (int) $cells[1], 'crc' => (int) $cells[2]];
            }
        }

        if (count($fingerprints) !== count($names)) {
            throw new \RuntimeException('عدد جداول نتيجة الفحص لا يطابق عدد جداول قاعدة الظل');
        }

        return $fingerprints;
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

    /**
     * Character set clause of the shadow database: the shop database's own defaults (sent with the db
     * copy), so tables created later without an explicit charset match on both sides; utf8mb4 when unknown.
     */
    public static function databaseDefaults(BackupFull $full): string
    {
        $charset = (string) $full->db_charset;
        $collation = (string) $full->db_collation;

        if (preg_match('/^[a-z0-9_]{1,64}$/', $charset) !== 1) {
            return 'CHARACTER SET utf8mb4';
        }

        return 'CHARACTER SET '.$charset.(preg_match('/^[a-z0-9_]{1,64}$/', $collation) === 1 ? ' COLLATE '.$collation : '');
    }
}
