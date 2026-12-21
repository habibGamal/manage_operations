<?php

use App\Events\BackupStatusUpdated;
use App\Jobs\ShadowApply;
use App\Jobs\ShadowRebuild;
use App\Models\AppInstance;
use App\Models\BackupFull;
use App\Models\BackupPiece;
use App\Models\BackupSetting;
use App\Models\BackupVerification;
use App\Services\Backup\ShadowDatabase;
use App\Services\Backup\TableFingerprint;
use Illuminate\Support\Facades\Event;

/*
 * Opt-in end-to-end test against a real MariaDB (binary log on, binlog_format=ROW, binlog_do_db=turbo_db):
 *
 *   BACKUP_E2E_MARIADB=1 \
 *   BACKUP_E2E_SOCKET=/path/mysqld.sock \          (default /tmp/e2e2/run/mysqld.sock)
 *   BACKUP_E2E_BINLOG_DIR=/path/to/datadir \       (where binlog.00000N files live)
 *   BACKUP_E2E_USER=root \                         (default root)
 *   php vendor/bin/pest tests/Feature/Agent/BackupShadowMariaDbTest.php
 *
 * It creates `turbo_db` (only when it does not exist, and drops it again) and `shadow_e2e_shop`.
 */

function e2eSql(string $sql, ?string $db = null): string
{
    $cmd = ['mariadb', '--socket='.getenv('BACKUP_E2E_SOCKET'), '--user='.(getenv('BACKUP_E2E_USER') ?: 'root'), '-N', '-B'];
    if ($db) {
        $cmd[] = $db;
    }
    $cmd[] = '-e';
    $cmd[] = $sql;
    $proc = proc_open($cmd, [1 => ['pipe', 'w'], 2 => ['pipe', 'w']], $pipes);
    $out = stream_get_contents($pipes[1]);
    $err = stream_get_contents($pipes[2]);
    if (proc_close($proc) !== 0) {
        throw new RuntimeException("mariadb failed: {$err}");
    }

    return trim($out);
}

/** Store the (closed) binlog file $file as piece $seq without flushing. */
function e2eStorePiece(AppInstance $instance, int $seq, string $dir, string $file): void
{
    $relative = "e2e-shop/e1/pieces/{$seq}-{$file}.gz";
    @mkdir(dirname(config('agent.backup_root').'/'.$relative), 0777, true);
    file_put_contents(config('agent.backup_root').'/'.$relative, gzencode(file_get_contents($dir.'/'.$file)));

    BackupPiece::create([
        'app_instance_id' => $instance->id, 'epoch' => 'e1', 'seq' => $seq, 'binlog_file' => $file, 'gtid_from' => '[]',
        'gtid_to' => '[]', 'sha256' => str_repeat('a', 64), 'chain' => str_repeat('b', 64), 'size' => 1, 'raw_size' => 1,
        'path' => $relative, 'received_at' => now(),
    ]);
}

/** Close the current binlog file and store the previous one as piece $seq. */
function e2ePiece(AppInstance $instance, int $seq, string $dir, string $gtidFrom): string
{
    e2eSql('FLUSH BINARY LOGS');
    $files = array_map(fn ($l) => explode("\t", $l)[0], explode("\n", e2eSql('SHOW BINARY LOGS')));
    $closed = $files[count($files) - 2];

    $relative = "e2e-shop/e1/pieces/{$seq}-{$closed}.gz";
    @mkdir(dirname(config('agent.backup_root').'/'.$relative), 0777, true);
    file_put_contents(config('agent.backup_root').'/'.$relative, gzencode(file_get_contents($dir.'/'.$closed)));

    BackupPiece::create([
        'app_instance_id' => $instance->id, 'epoch' => 'e1', 'seq' => $seq, 'binlog_file' => $closed, 'gtid_from' => $gtidFrom,
        'gtid_to' => '[]', 'sha256' => str_repeat('a', 64), 'chain' => str_repeat('b', 64), 'size' => 1, 'raw_size' => 1,
        'path' => $relative, 'received_at' => now(),
    ]);

    return $closed;
}

test('ShadowRebuild and ShadowApply replay a real dump and real binlog pieces into shadow_e2e_shop', function () {
    $dir = (string) getenv('BACKUP_E2E_BINLOG_DIR');
    expect(is_dir($dir))->toBeTrue();

    $root = sys_get_temp_dir().'/backup-e2e-'.uniqid();
    config([
        'agent.backup_root' => $root,
        'agent.shadow.username' => getenv('BACKUP_E2E_USER') ?: 'root',
        'agent.shadow.password' => null,
        'agent.shadow.socket' => getenv('BACKUP_E2E_SOCKET'),
    ]);
    Event::fake([BackupStatusUpdated::class]);

    $createdSource = e2eSql("SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME='turbo_db'") === '0';
    $createdSource && e2eSql('CREATE DATABASE turbo_db');
    $shadowName = 'shadow_e2e_shop';
    e2eSql("DROP DATABASE IF EXISTS `{$shadowName}`");

    try {
        e2eSql('CREATE TABLE e2e_t (id INT PRIMARY KEY AUTO_INCREMENT, v VARCHAR(40)) ENGINE=InnoDB', 'turbo_db');
        e2eSql("INSERT INTO e2e_t (v) VALUES ('before-dump-1'),('before-dump-2')", 'turbo_db');

        // the same dump command the agent runs (agent-protocol 8.3)
        $dump = $root.'/full.sql.gz';
        @mkdir($root, 0777, true);
        $socket = escapeshellarg((string) getenv('BACKUP_E2E_SOCKET'));
        $user = escapeshellarg(getenv('BACKUP_E2E_USER') ?: 'root');
        exec("mariadb-dump --socket={$socket} --user={$user} --single-transaction --flush-logs --master-data=2 --gtid --routines --triggers --events --hex-blob --default-character-set=utf8mb4 turbo_db | gzip > ".escapeshellarg($dump), $o, $code);
        expect($code)->toBe(0);
        $head = implode("\n", array_slice(gzfile($dump), 0, 60));
        expect(preg_match("/MASTER_LOG_FILE='([^']+)', MASTER_LOG_POS=(\d+)/", $head, $m))->toBe(1);
        [, $binlogFile, $binlogPos] = $m;

        $instance = AppInstance::factory()->create(['app_id' => 'e2e-shop']);
        BackupSetting::create(['app_instance_id' => $instance->id, 'enabled' => true, 'interval_minutes' => 30, 'epoch' => 'e1', 'enabled_at' => now()]);
        $full = BackupFull::create([
            'app_instance_id' => $instance->id, 'epoch' => 'e1', 'kind' => 'db', 'status' => 'complete', 'size' => filesize($dump),
            'sha256' => hash_file('sha256', $dump), 'chunk_size' => 1, 'chunks' => 1, 'binlog_file' => $binlogFile, 'binlog_pos' => (int) $binlogPos,
            'gtid_pos' => '[]', 'made_at' => now(), 'received_at' => now(), 'path' => 'e2e-shop/e1/fulls/full.sql.gz',
        ]);
        @mkdir($root.'/e2e-shop/e1/fulls', 0777, true);
        rename($dump, $root.'/'.$full->path);

        // changes after the dump: piece 1
        e2eSql("INSERT INTO e2e_t (v) VALUES ('piece-1-a'),('piece-1-b')", 'turbo_db');
        e2eSql("UPDATE e2e_t SET v='changed' WHERE v='before-dump-1'", 'turbo_db');
        expect(e2ePiece($instance, 1, $dir, '[]'))->toBe($binlogFile);

        (new ShadowRebuild($instance->id))->handle(app(ShadowDatabase::class));

        $setting = BackupSetting::first();
        expect($setting->shadow_error)->toBeNull()->and($setting->shadow_state)->toBe('in_sync')->and($setting->shadow_applied_seq)->toBe(1);
        expect(e2eSql('SELECT GROUP_CONCAT(v ORDER BY id) FROM e2e_t', $shadowName))->toBe('changed,before-dump-2,piece-1-a,piece-1-b');

        // a later piece: ShadowApply picks up from next_seq
        e2eSql("INSERT INTO e2e_t (v) VALUES ('piece-2')", 'turbo_db');
        e2eSql("DELETE FROM e2e_t WHERE v='before-dump-2'", 'turbo_db');
        e2ePiece($instance, 2, $dir, '[]');

        (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

        expect(BackupSetting::first()->shadow_applied_seq)->toBe(2)->and(BackupSetting::first()->shadow_state)->toBe('in_sync');
        expect(e2eSql('SELECT GROUP_CONCAT(v ORDER BY id) FROM e2e_t', $shadowName))->toBe('changed,piece-1-a,piece-1-b,piece-2');
        expect(e2eSql("SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA='turbo_db' AND TABLE_NAME='e2e_t'"))->toBe('1'); // source untouched
    } finally {
        e2eSql("DROP DATABASE IF EXISTS `{$shadowName}`");
        $createdSource ? e2eSql('DROP DATABASE IF EXISTS turbo_db') : e2eSql('DROP TABLE IF EXISTS e2e_t', 'turbo_db');
        exec('rm -rf '.escapeshellarg($root));
    }
})->skip(fn () => ! getenv('BACKUP_E2E_MARIADB'), 'set BACKUP_E2E_MARIADB=1 (and BACKUP_E2E_SOCKET, BACKUP_E2E_BINLOG_DIR) to run against a real MariaDB');

/**
 * The nightly check against a real MariaDB: the shop side is run exactly like the agent does (agent-protocol 9.1:
 * lock, consistent snapshot, FLUSH BINARY LOGS, SHOW MASTER STATUS, unlock, fingerprints, commit, in one session)
 * and the server side is ShadowApply's comparison.
 */
test('ShadowApply compares real per-table fingerprints at the snapshot file boundary', function () {
    $dir = (string) getenv('BACKUP_E2E_BINLOG_DIR');
    expect(is_dir($dir))->toBeTrue();

    $root = sys_get_temp_dir().'/backup-e2e-'.uniqid();
    config([
        'agent.backup_root' => $root,
        'agent.shadow.username' => getenv('BACKUP_E2E_USER') ?: 'root',
        'agent.shadow.password' => null,
        'agent.shadow.socket' => getenv('BACKUP_E2E_SOCKET'),
    ]);
    Event::fake([BackupStatusUpdated::class]);

    $createdSource = e2eSql("SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME='turbo_db'") === '0';
    $createdSource && e2eSql('CREATE DATABASE turbo_db');
    $shadowName = 'shadow_e2e_shop';
    e2eSql("DROP DATABASE IF EXISTS `{$shadowName}`");

    try {
        e2eSql('CREATE TABLE e2e_fp (id INT PRIMARY KEY AUTO_INCREMENT, name VARCHAR(40), note TEXT NULL, blob_col BLOB NULL, bits BIT(5) NULL, '
            .'price DECIMAL(10,2) NULL, ts TIMESTAMP NULL DEFAULT NULL, dt DATETIME NULL, flt DOUBLE NULL, kind ENUM(\'a\',\'b\') NULL) ENGINE=InnoDB', 'turbo_db');
        e2eSql('CREATE TABLE e2e_empty (id INT PRIMARY KEY)', 'turbo_db');
        e2eSql('CREATE VIEW e2e_view AS SELECT id FROM e2e_fp', 'turbo_db');
        e2eSql('INSERT INTO e2e_fp (name, note, blob_col, bits, price, ts, dt, flt, kind) VALUES '
            ."('طلب قبل النسخة', NULL, X'00FF10', b'10101', 12.50, '2026-12-18 10:00:00', '2026-12-18 10:00:00', 1.5, 'a'), "
            ."('N', 'N', NULL, NULL, NULL, NULL, NULL, NULL, NULL)", 'turbo_db');

        $dump = $root.'/full.sql.gz';
        @mkdir($root, 0777, true);
        $socket = escapeshellarg((string) getenv('BACKUP_E2E_SOCKET'));
        $user = escapeshellarg(getenv('BACKUP_E2E_USER') ?: 'root');
        exec("mariadb-dump --socket={$socket} --user={$user} --single-transaction --flush-logs --master-data=2 --gtid --routines --triggers --events --hex-blob --default-character-set=utf8mb4 turbo_db | gzip > ".escapeshellarg($dump), $o, $code);
        expect($code)->toBe(0);
        $head = implode("\n", array_slice(gzfile($dump), 0, 60));
        expect(preg_match("/MASTER_LOG_FILE='([^']+)', MASTER_LOG_POS=(\d+)/", $head, $m))->toBe(1);
        [, $binlogFile, $binlogPos] = $m;

        $instance = AppInstance::factory()->create(['app_id' => 'e2e-shop']);
        BackupSetting::create(['app_instance_id' => $instance->id, 'enabled' => true, 'interval_minutes' => 30, 'epoch' => 'e1', 'enabled_at' => now()]);
        $full = BackupFull::create([
            'app_instance_id' => $instance->id, 'epoch' => 'e1', 'kind' => 'db', 'status' => 'complete', 'size' => filesize($dump),
            'sha256' => hash_file('sha256', $dump), 'chunk_size' => 1, 'chunks' => 1, 'binlog_file' => $binlogFile, 'binlog_pos' => (int) $binlogPos,
            'gtid_pos' => '[]', 'made_at' => now(), 'received_at' => now(), 'path' => 'e2e-shop/e1/fulls/full.sql.gz',
        ]);
        @mkdir($root.'/e2e-shop/e1/fulls', 0777, true);
        rename($dump, $root.'/'.$full->path);

        // piece 1 = the dump's own file
        e2eSql("INSERT INTO e2e_fp (name, note, blob_col, kind) VALUES ('piece one', 'مرحبا', X'DEADBEEF', 'b')", 'turbo_db');
        e2ePiece($instance, 1, $dir, '[]');

        (new ShadowRebuild($instance->id))->handle(app(ShadowDatabase::class));
        expect(BackupSetting::first()->shadow_error)->toBeNull()->and(BackupSetting::first()->shadow_applied_seq)->toBe(1);

        // more shop changes that live in the file that the snapshot closes (piece 2)
        e2eSql("UPDATE e2e_fp SET note = NULL, price = 99.99, flt = 0.1 WHERE name = 'piece one'; DELETE FROM e2e_fp WHERE name = 'N'; "
            ."INSERT INTO e2e_fp (name, bits, ts) VALUES ('piece two', b'00001', '2026-12-19 03:04:05')", 'turbo_db');

        // ---- the shop side, as the agent does it ----
        $columns = [];
        foreach (explode("\n", e2eSql('SELECT t.TABLE_NAME, c.COLUMN_NAME, c.DATA_TYPE FROM information_schema.TABLES t JOIN information_schema.COLUMNS c '
            ."ON c.TABLE_SCHEMA = t.TABLE_SCHEMA AND c.TABLE_NAME = t.TABLE_NAME WHERE t.TABLE_SCHEMA = 'turbo_db' AND t.TABLE_TYPE = 'BASE TABLE' "
            .'ORDER BY t.TABLE_NAME, c.ORDINAL_POSITION')) as $line) {
            [$table, $column, $type] = explode("\t", $line);
            $columns[$table][] = [$column, $type];
        }
        expect(array_keys($columns))->toBe(['e2e_empty', 'e2e_fp']); // the view is not a base table

        $script = 'FLUSH TABLES WITH READ LOCK; START TRANSACTION WITH CONSISTENT SNAPSHOT; FLUSH BINARY LOGS; SHOW MASTER STATUS; UNLOCK TABLES; ';
        foreach ($columns as $table => $cols) {
            $script .= TableFingerprint::select($table, $cols, null, $table).'; ';
        }
        $out = explode("\n", e2eSql($script.'COMMIT', 'turbo_db'));
        $snapshotFile = explode("\t", array_shift($out))[0];
        $tables = [];
        foreach ($out as $line) {
            [$table, $rowCount, $crc] = explode("\t", $line);
            $tables[$table] = ['rows' => (int) $rowCount, 'crc' => (int) $crc];
        }
        expect($tables['e2e_fp']['rows'])->toBe(3)->and($tables['e2e_empty'])->toBe(['rows' => 0, 'crc' => 0]);

        // the file before the snapshot file becomes piece 2 (a normal piece), the snapshot file itself is not stored yet
        $files = array_map(fn ($l) => explode("\t", $l)[0], explode("\n", e2eSql('SHOW BINARY LOGS')));
        $closed = $files[array_search($snapshotFile, $files, true) - 1];
        e2eStorePiece($instance, 2, $dir, $closed);

        $check = BackupVerification::create([
            'app_instance_id' => $instance->id, 'command_id' => (string) \Illuminate\Support\Str::uuid(), 'epoch' => 'e1',
            'snapshot_file' => $snapshotFile, 'taken_at' => now(), 'duration_ms' => 1, 'shop_result' => $tables, 'status' => 'waiting_shadow',
        ]);

        (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

        $check->refresh();
        expect(BackupSetting::first()->shadow_error)->toBeNull()->and(BackupSetting::first()->shadow_applied_seq)->toBe(2);
        expect($check->error)->toBeNull()->and($check->differing)->toBe([])->and($check->status)->toBe('match');

        // now the shadow drifts: a changed row, and a table that only exists on the shadow
        e2eSql("UPDATE e2e_fp SET name = 'tampered' WHERE name = 'piece two'; CREATE TABLE e2e_extra (id INT)", $shadowName);
        $second = BackupVerification::create([
            'app_instance_id' => $instance->id, 'command_id' => (string) \Illuminate\Support\Str::uuid(), 'epoch' => 'e1',
            'snapshot_file' => $snapshotFile, 'taken_at' => now(), 'duration_ms' => 1, 'shop_result' => $tables, 'status' => 'waiting_shadow',
        ]);

        (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

        $second->refresh();
        expect($second->status)->toBe('mismatch')->and(array_column($second->differing, 'table'))->toBe(['e2e_extra', 'e2e_fp'])
            ->and($second->differing[0])->toMatchArray(['shop_rows' => null, 'shadow_rows' => 0])
            ->and($second->differing[1])->toMatchArray(['shop_rows' => 3, 'shadow_rows' => 3]);
        expect($second->differing[1]['shop_crc'])->not->toBe($second->differing[1]['shadow_crc']);
    } finally {
        e2eSql("DROP DATABASE IF EXISTS `{$shadowName}`");
        $createdSource ? e2eSql('DROP DATABASE IF EXISTS turbo_db') : e2eSql('DROP VIEW IF EXISTS e2e_view; DROP TABLE IF EXISTS e2e_fp, e2e_empty', 'turbo_db');
        exec('rm -rf '.escapeshellarg($root));
    }
})->skip(fn () => ! getenv('BACKUP_E2E_MARIADB'), 'set BACKUP_E2E_MARIADB=1 (and BACKUP_E2E_SOCKET, BACKUP_E2E_BINLOG_DIR) to run against a real MariaDB');
