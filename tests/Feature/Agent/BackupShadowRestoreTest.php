<?php

use App\Enums\CommandStatus;
use App\Events\BackupStatusUpdated;
use App\Jobs\BuildRestoreFile;
use App\Jobs\ShadowApply;
use App\Jobs\ShadowRebuild;
use App\Models\AgentCommand;
use App\Models\AppInstance;
use App\Models\BackupFull;
use App\Models\BackupPiece;
use App\Models\BackupRestore;
use App\Models\BackupSetting;
use App\Models\User;
use App\Services\Backup\ShadowDatabase;
use Illuminate\Contracts\Process\ProcessResult;
use Illuminate\Process\PendingProcess;
use Illuminate\Support\Facades\Bus;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\Event;
use Illuminate\Support\Facades\Process;

beforeEach(function () {
    $this->backupRoot = sys_get_temp_dir().'/backup-sr-test-'.uniqid();
    config(['agent.backup_root' => $this->backupRoot]);
    Event::fake([BackupStatusUpdated::class]);
});

afterEach(function () {
    if (is_dir($this->backupRoot)) {
        exec('rm -rf '.escapeshellarg($this->backupRoot));
    }
});

function srFile(string $relative, string $content): string
{
    $path = test()->backupRoot.'/'.$relative;
    @mkdir(dirname($path), 0777, true);
    file_put_contents($path, $content);

    return $relative;
}

/** Instance with backup on, one complete db copy (binlog.000010 @ 389) and pieces 1..3 (files 10, 11, 12). */
function srInstance(): array
{
    $instance = AppInstance::factory()->create(['app_id' => 'Nemis-1', 'app_name' => 'Nemis Cafe']);
    BackupSetting::create(['app_instance_id' => $instance->id, 'enabled' => true, 'interval_minutes' => 30, 'epoch' => 'e1', 'enabled_at' => now()]);

    $full = BackupFull::create([
        'app_instance_id' => $instance->id, 'epoch' => 'e1', 'kind' => 'db', 'status' => 'complete', 'size' => 1,
        'sha256' => str_repeat('c', 64), 'chunk_size' => 1, 'chunks' => 1, 'binlog_file' => 'binlog.000010', 'binlog_pos' => 389,
        'gtid_pos' => '[0-1-50]', 'made_at' => '2026-12-18 01:00:00', 'received_at' => '2026-12-18 01:05:00',
    ]);
    $full->update(['path' => srFile("Nemis-1/e1/fulls/{$full->id}.sql.gz", gzencode("CREATE TABLE t (a int);\n"))]);

    foreach ([[1, 'binlog.000010'], [2, 'binlog.000011'], [3, 'binlog.000012']] as [$seq, $file]) {
        BackupPiece::create([
            'app_instance_id' => $instance->id, 'epoch' => 'e1', 'seq' => $seq, 'binlog_file' => $file,
            'gtid_from' => '[0-1-'.(50 + $seq - 1).']', 'gtid_to' => '[0-1-'.(50 + $seq).']',
            'sha256' => str_repeat('a', 64), 'chain' => str_repeat('b', 64), 'size' => 1, 'raw_size' => 1,
            'path' => srFile("Nemis-1/e1/pieces/{$seq}.gz", gzencode("binlog-{$seq}")), 'received_at' => now(),
        ]);
    }

    return [$instance->fresh(), $full->fresh()];
}

/** The shell line (or argv) of a faked process, for assertions. */
function srLine(PendingProcess $process): string
{
    $command = $process->command;

    return is_array($command) ? implode(' ', $command) : (string) $command;
}

function srShadowOn(): void
{
    config(['agent.shadow.username' => 'shadow', 'agent.shadow.password' => 'pw', 'agent.shadow.socket' => null]);
}

test('the shadow database name is lower-cased and sanitised, and the feature is off without a username', function () {
    $instance = AppInstance::factory()->create(['app_id' => 'Nemis-Cafe.1']);

    expect(ShadowDatabase::databaseName($instance))->toBe('shadow_nemis_cafe_1')
        ->and(ShadowDatabase::enabled())->toBeFalse();

    srShadowOn();
    expect(ShadowDatabase::enabled())->toBeTrue();
});

test('with the shadow off the jobs do nothing and the page says it is off', function () {
    $this->withoutVite();
    Process::fake();
    [$instance] = srInstance();

    (new ShadowRebuild($instance->id))->handle(app(ShadowDatabase::class));
    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));
    Process::assertNothingRan();

    $user = User::factory()->create();
    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/shadow/rebuild")->assertSessionHas('error');
    $this->actingAs($user)->get("/app-instances/{$instance->id}")->assertInertia(fn ($p) => $p
        ->where('backup.shadow.enabled', false)->where('backup.shadow.state', 'off'));
});

test('the rebuild button queues the job on the backup queue and shows building', function () {
    Bus::fake([ShadowRebuild::class]);
    srShadowOn();
    [$instance] = srInstance();
    $user = User::factory()->create();

    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/shadow/rebuild")->assertSessionHas('success');

    Bus::assertDispatched(ShadowRebuild::class, fn ($job) => $job->queue === 'backup' && $job->instanceId === $instance->id);
    expect(BackupSetting::first()->shadow_state)->toBe('building');
});

test('rebuild drops, imports the newest copy and applies every piece with the right binlog flags', function () {
    srShadowOn();
    Process::fake(['*' => Process::result('')]);
    [$instance, $full] = srInstance();

    (new ShadowRebuild($instance->id))->handle(app(ShadowDatabase::class));

    Process::assertRan(fn (PendingProcess $p) => str_contains(srLine($p), 'DROP DATABASE IF EXISTS `shadow_nemis_1`; CREATE DATABASE `shadow_nemis_1`')
        && str_contains(srLine($p), '--user=shadow') && ($p->environment['MYSQL_PWD'] ?? null) === 'pw');
    Process::assertRan(fn (PendingProcess $p) => str_contains(srLine($p), 'gzip -dc') && str_contains(srLine($p), $full->path)
        && str_contains(srLine($p), 'sql_log_bin=0') && str_contains(srLine($p), "'shadow_nemis_1'") && $p->command[0] === 'bash');
    Process::assertRan(fn (PendingProcess $p) => str_contains(srLine($p), '--rewrite-db=turbo_db->shadow_nemis_1')
        && str_contains(srLine($p), '--start-position=389') && str_contains(srLine($p), '1.gz') === false);
    Process::assertRanTimes(fn (PendingProcess $p) => str_contains(srLine($p), '--rewrite-db='), 3);
    Process::assertRanTimes(fn (PendingProcess $p) => str_contains(srLine($p), '--start-position='), 1);

    $setting = BackupSetting::first();
    expect($setting->shadow_state)->toBe('in_sync')->and($setting->shadow_base_full_id)->toBe($full->id)
        ->and($setting->shadow_applied_seq)->toBe(3)->and($setting->shadow_next_seq)->toBe(4)
        ->and($setting->shadow_applied_gtid)->toBe('[0-1-53]')->and($setting->shadow_error)->toBeNull();
    Event::assertDispatched(BackupStatusUpdated::class);
});

test('sourceName falls back to turbo_db for a missing or unsafe name', function () {
    [$instance] = srInstance();
    expect(ShadowDatabase::sourceName($instance))->toBe('turbo_db');
});

test('a failed import puts the shadow in error with the text and applies nothing', function () {
    srShadowOn();
    Process::fake(fn (PendingProcess $p) => str_contains(srLine($p), 'gzip -dc')
        ? Process::result('', 'ERROR 1045 denied', 1)
        : Process::result(''));
    [$instance] = srInstance();

    (new ShadowRebuild($instance->id))->handle(app(ShadowDatabase::class));

    $setting = BackupSetting::first();
    expect($setting->shadow_state)->toBe('error')->and($setting->shadow_error)->toContain('denied')->and($setting->shadow_applied_seq)->toBeNull();
    Process::assertRanTimes(fn (PendingProcess $p) => str_contains(srLine($p), '--rewrite-db='), 0);
});

test('apply stops at the first failing piece and the next apply retries from the same piece', function () {
    srShadowOn();
    [$instance, $full] = srInstance();
    BackupSetting::query()->update(['shadow_base_full_id' => $full->id, 'shadow_next_seq' => 1, 'shadow_state' => 'behind']);

    $calls = 0;
    Process::fake(function (PendingProcess $p) use (&$calls) {
        $calls++;

        return $calls === 2 ? Process::result('', 'ERROR at piece two', 1) : Process::result('');
    });

    app(ShadowDatabase::class)->apply($instance);

    $setting = BackupSetting::first();
    expect($setting->shadow_state)->toBe('error')->and($setting->shadow_error)->toContain('#2')->toContain('piece two')
        ->and($setting->shadow_applied_seq)->toBe(1)->and($setting->shadow_next_seq)->toBe(2);

    Process::fake(['*' => Process::result('')]);
    app(ShadowDatabase::class)->apply($instance);

    // the recording keeps both runs: 2 before the failure (pieces 1 and 2) + 2 on the retry (pieces 2 and 3)
    Process::assertRanTimes(fn (PendingProcess $p) => str_contains(srLine($p), '--rewrite-db='), 4);
    $setting = BackupSetting::first();
    expect($setting->shadow_state)->toBe('in_sync')->and($setting->shadow_applied_seq)->toBe(3)->and($setting->shadow_error)->toBeNull();
});

test('a job that finds the per-instance lock taken does not run', function () {
    srShadowOn();
    Process::fake();
    [$instance] = srInstance();
    $lock = Cache::lock(ShadowDatabase::lockKey($instance->id), 60);
    expect($lock->get())->toBeTrue();

    (new ShadowRebuild($instance->id))->handle(app(ShadowDatabase::class));
    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));
    Process::assertNothingRan();

    $lock->release();
    expect((new ShadowRebuild(1))->queue)->toBe('backup')->and((new ShadowApply(1))->queue)->toBe('backup');
});

test('the jobs are unique per instance', function () {
    expect((new ShadowRebuild(5))->uniqueId())->toBe('shadow-rebuild:5')->and((new ShadowApply(5))->uniqueId())->toBe('shadow-apply:5');
});

test('summary reports behind with the waiting pieces, and in_sync when none wait', function () {
    srShadowOn();
    [$instance, $full] = srInstance();
    BackupSetting::query()->update(['shadow_base_full_id' => $full->id, 'shadow_next_seq' => 3, 'shadow_state' => 'in_sync']);

    $summary = app(ShadowDatabase::class)->summary($instance, BackupSetting::first());
    expect($summary['state'])->toBe('behind')->and($summary['waiting_pieces'])->toBe(1)->and($summary['database'])->toBe('shadow_nemis_1');

    BackupSetting::query()->update(['shadow_next_seq' => 4]);
    expect(app(ShadowDatabase::class)->summary($instance, BackupSetting::first())['state'])->toBe('in_sync');
});

test('a stored piece queues an apply only when the shadow is on and was built', function () {
    Bus::fake([ShadowApply::class]);
    [$instance, $agent, $key] = test()->enrolledAgent(['app_id' => 'nemis']);
    BackupSetting::create(['app_instance_id' => $instance->id, 'enabled' => true, 'interval_minutes' => 30, 'epoch' => 'epoch-1', 'enabled_at' => now()]);

    $put = function (int $seq, string $body, string $prev, string $from) use ($key) {
        $server = test()->transformHeadersToServerVars([
            'Authorization' => 'Bearer '.$key, 'Content-Type' => 'application/octet-stream', 'X-Backup-Epoch' => 'epoch-1',
            'X-Piece-Sha256' => hash('sha256', $body), 'X-Binlog-File' => 'binlog.000318', 'X-Gtid-From' => $from,
            'X-Gtid-To' => '[0-1-'.(200 + $seq).']', 'X-Raw-Size' => '10', 'X-Prev-Chain' => $prev,
        ]);

        return test()->call('PUT', "/api/agent/v1/backup/pieces/{$seq}", [], [], [], $server, $body);
    };

    $first = $put(1, 'one', '', '[0-1-100]')->assertCreated();
    Bus::assertNotDispatched(ShadowApply::class); // shadow off

    srShadowOn();
    $second = $put(2, 'two', $first->json('chain'), '[0-1-201]')->assertCreated();
    Bus::assertNotDispatched(ShadowApply::class); // not built yet

    BackupSetting::query()->update(['shadow_base_full_id' => (string) \Illuminate\Support\Str::uuid()]);
    $put(3, 'three', $second->json('chain'), '[0-1-202]')->assertCreated();
    Bus::assertDispatched(ShadowApply::class, fn ($job) => $job->queue === 'backup' && $job->instanceId === $instance->id);
});

// ---- restore -------------------------------------------------------------------------------------------

test('a restore for the latest state is built with the dump, a header and every piece', function () {
    Process::fake(['*' => Process::result('')]);
    [$instance, $full] = srInstance();
    $restore = BackupRestore::create(['app_instance_id' => $instance->id, 'status' => 'building']);

    (new BuildRestoreFile($restore->id))->handle(app(\App\Services\Backup\RestoreBuilder::class));

    $restore->refresh();
    expect($restore->status)->toBe('ready')->and($restore->last_seq)->toBe(3)->and($restore->backup_full_id)->toBe($full->id)
        ->and($restore->path)->toBe('Nemis-1/restores/'.$restore->id.'.sql.gz');
    $file = $this->backupRoot.'/'.$restore->path;
    expect($restore->size)->toBe(filesize($file))->and($restore->sha256)->toBe(hash_file('sha256', $file));

    $text = implode('', gzfile($file));
    expect($text)->toContain('-- shop: Nemis Cafe (Nemis-1)')->toContain('-- target: latest')->toContain("-- full copy: {$full->id}")
        ->toContain('-- pieces used: 3')->toContain('CREATE TABLE t');

    Process::assertRanTimes(fn (PendingProcess $p) => str_contains(srLine($p), 'mariadb-binlog'), 3);
    Process::assertRanTimes(fn (PendingProcess $p) => str_contains(srLine($p), '--start-position=389'), 1);
    Process::assertRanTimes(fn (PendingProcess $p) => str_contains(srLine($p), '--stop-datetime'), 0);
    Process::assertRan(fn (PendingProcess $p) => ($p->environment['TZ'] ?? null) === 'Africa/Cairo');
});

test('a restore for a target time uses the newest copy before it and stops at the target in Cairo time', function () {
    Process::fake(['*' => Process::result('')]);
    [$instance] = srInstance();
    // a second, newer copy that must not be used for an earlier target
    $newer = BackupFull::create([
        'app_instance_id' => $instance->id, 'epoch' => 'e1', 'kind' => 'db', 'status' => 'complete', 'size' => 1, 'sha256' => str_repeat('d', 64),
        'chunk_size' => 1, 'chunks' => 1, 'binlog_file' => 'binlog.000011', 'binlog_pos' => 100, 'gtid_pos' => '[]',
        'made_at' => '2026-12-19 01:00:00', 'received_at' => now(),
        'path' => srFile('Nemis-1/e1/fulls/newer.sql.gz', gzencode('NEWER')),
    ]);

    // 2026-12-18 12:30:59 UTC = 14:30:59 in Cairo (UTC+2 in December)
    $restore = BackupRestore::create(['app_instance_id' => $instance->id, 'status' => 'building', 'target_at' => '2026-12-18 12:30:59']);
    (new BuildRestoreFile($restore->id))->handle(app(\App\Services\Backup\RestoreBuilder::class));

    $restore->refresh();
    expect($restore->status)->toBe('ready')->and($restore->backup_full_id)->not->toBe($newer->id);
    expect(implode('', gzfile($this->backupRoot.'/'.$restore->path)))->toContain('-- target: 2026-12-18 14:30:59 (Africa/Cairo)')->not->toContain('NEWER');
    Process::assertRan(fn (PendingProcess $p) => str_contains(srLine($p), "--stop-datetime='2026-12-18 14:30:59'") || str_contains(srLine($p), '--stop-datetime=2026-12-18 14:30:59'));
});

test('a restore with a missing piece file fails with the reason', function () {
    Process::fake(['*' => Process::result('')]);
    [$instance] = srInstance();
    unlink($this->backupRoot.'/Nemis-1/e1/pieces/2.gz');
    $restore = BackupRestore::create(['app_instance_id' => $instance->id, 'status' => 'building']);

    (new BuildRestoreFile($restore->id))->handle(app(\App\Services\Backup\RestoreBuilder::class));

    $restore->refresh();
    expect($restore->status)->toBe('failed')->and($restore->error)->toContain('#2')->and($restore->path)->toBeNull();
});

test('a failing mariadb-binlog fails the restore', function () {
    Process::fake(['*' => Process::result('', 'binlog broke', 1)]);
    [$instance] = srInstance();
    $restore = BackupRestore::create(['app_instance_id' => $instance->id, 'status' => 'building']);

    (new BuildRestoreFile($restore->id))->handle(app(\App\Services\Backup\RestoreBuilder::class));

    expect($restore->fresh()->status)->toBe('failed')->and($restore->fresh()->error)->toContain('binlog broke');
});

test('the restore form validates, converts Cairo time to UTC and refuses times outside the window', function () {
    Bus::fake([BuildRestoreFile::class]);
    [$instance] = srInstance();
    $user = User::factory()->create();
    $url = "/app-instances/{$instance->id}/backup/restores";

    $this->actingAs($user)->post($url, ['mode' => 'time'])->assertSessionHasErrors('target');
    $this->actingAs($user)->post($url, ['mode' => 'nope'])->assertSessionHasErrors('mode');
    $this->actingAs($user)->post($url, ['mode' => 'time', 'target' => '2026-12-17T10:00'])->assertSessionHas('error'); // before the oldest copy
    $this->actingAs($user)->post($url, ['mode' => 'time', 'target' => '2099-01-01T10:00'])->assertSessionHas('error'); // future
    expect(BackupRestore::count())->toBe(0);

    $this->actingAs($user)->post($url, ['mode' => 'time', 'target' => '2026-12-18T14:30'])->assertSessionHas('success');
    $restore = BackupRestore::firstOrFail();
    expect($restore->target_at->toIso8601String())->toBe('2026-12-18T12:30:59+00:00')->and($restore->status)->toBe('building')
        ->and($restore->created_by)->toBe($user->id);
    Bus::assertDispatched(BuildRestoreFile::class, fn ($job) => $job->queue === 'backup' && $job->restoreId === $restore->id);

    $this->actingAs($user)->post($url, ['mode' => 'latest'])->assertSessionHas('success');
    expect(BackupRestore::count())->toBe(2)->and(BackupRestore::whereNull('target_at')->count())->toBe(1);
});

test('a restore cannot be requested without a complete db copy, or by guests', function () {
    $instance = AppInstance::factory()->create();
    $url = "/app-instances/{$instance->id}/backup/restores";

    $this->post($url, ['mode' => 'latest'])->assertRedirect('/login');
    $this->actingAs(User::factory()->create())->post($url, ['mode' => 'latest'])->assertSessionHas('error');
    expect(BackupRestore::count())->toBe(0);
});

/** @return array{0: AppInstance, 1: BackupRestore, 2: string, 3: string} instance, restore, agent key, file bytes */
function srReadyRestore(): array
{
    [$instance, $agent, $key] = test()->enrolledAgent(['app_id' => 'nemis', 'app_name' => 'Nemis Cafe']);
    BackupSetting::create(['app_instance_id' => $instance->id, 'enabled' => true, 'interval_minutes' => 30, 'epoch' => 'e1', 'enabled_at' => now()]);
    $bytes = gzencode(str_repeat('INSERT INTO t VALUES (1);', 50));
    $restore = BackupRestore::create([
        'app_instance_id' => $instance->id, 'status' => 'ready', 'target_at' => '2026-12-18 12:00:00', 'size' => strlen($bytes),
        'sha256' => hash('sha256', $bytes), 'path' => srFile('nemis/restores/r1.sql.gz', $bytes),
    ]);

    return [$instance, $restore, $key, $bytes];
}

test('the user downloads a ready restore file, guests and other shops cannot', function () {
    [$instance, $restore, , $bytes] = srReadyRestore();
    $user = User::factory()->create();
    $url = "/app-instances/{$instance->id}/backup/restores/{$restore->id}/download";

    $response = $this->actingAs($user)->get($url)->assertOk();
    expect($response->baseResponse->getFile()->getContent())->toBe($bytes);
    $response->assertDownload('restore-nemis-20261218-140000.sql.gz');

    $other = AppInstance::factory()->create();
    $this->actingAs($user)->get("/app-instances/{$other->id}/backup/restores/{$restore->id}/download")->assertNotFound();

    $restore->update(['status' => 'building']);
    $this->actingAs($user)->get($url)->assertSessionHas('error');

    auth()->logout();
    $this->get($url)->assertRedirect('/login');
});

test('the agent downloads the restore file with Range resume, and gets 404 or 409 otherwise', function () {
    [$instance, $restore, $key, $bytes] = srReadyRestore();
    $url = "/api/agent/v1/backup/restores/{$restore->id}/download";

    $this->get($url)->assertUnauthorized();

    $full = $this->get($url, $this->bearer($key))->assertOk();
    expect($full->baseResponse->getFile()->getContent())->toBe($bytes);
    $full->assertHeader('X-Restore-Sha256', $restore->sha256)->assertHeader('Accept-Ranges', 'bytes');

    $part = $this->get($url, $this->bearer($key) + ['Range' => 'bytes=10-']);
    $part->assertStatus(206)->assertHeader('Content-Range', 'bytes 10-'.(strlen($bytes) - 1).'/'.strlen($bytes));
    ob_start();
    $part->baseResponse->sendContent();
    expect(ob_get_clean())->toBe(substr($bytes, 10));

    $this->get('/api/agent/v1/backup/restores/'.\Illuminate\Support\Str::uuid().'/download', $this->bearer($key))->assertNotFound();

    [, $otherRestore] = srReadyRestore2();
    $this->get("/api/agent/v1/backup/restores/{$otherRestore->id}/download", $this->bearer($key))->assertNotFound();

    $restore->update(['status' => 'failed']);
    $this->get($url, $this->bearer($key))->assertStatus(409)->assertJson(['error' => 'not_ready']);
});

function srReadyRestore2(): array
{
    $instance = AppInstance::factory()->create();
    $restore = BackupRestore::create(['app_instance_id' => $instance->id, 'status' => 'ready', 'size' => 1, 'sha256' => 'x', 'path' => srFile('other/restores/r2.sql.gz', 'x')]);

    return [$instance, $restore];
}

test('sending a restore to the shop needs the typed shop name and a ready file, and issues backup.restore', function () {
    [$instance, $restore, $key] = srReadyRestore();
    $user = User::factory()->create();
    $url = "/app-instances/{$instance->id}/backup/restores/{$restore->id}/send";

    $this->actingAs($user)->post($url, [])->assertSessionHasErrors('shop_name');
    $this->actingAs($user)->post($url, ['shop_name' => 'wrong'])->assertSessionHasErrors('shop_name');
    expect(AgentCommand::where('type', 'backup.restore')->count())->toBe(0);

    $this->actingAs($user)->post($url, ['shop_name' => ' Nemis Cafe '])->assertSessionHas('success');

    $command = AgentCommand::where('type', 'backup.restore')->firstOrFail();
    expect($command->args)->toBe(['restore_id' => $restore->id, 'size' => $restore->size, 'sha256' => $restore->sha256])
        ->and($command->issued_by)->toBe($user->id)
        ->and($restore->fresh()->status)->toBe('sent')->and($restore->fresh()->command_id)->toBe($command->id);

    // the same command is signed and handed to the agent
    $envelope = $this->getJson('/api/agent/v1/commands/next', $this->bearer($key))->assertOk()->json();
    $payload = json_decode(base64_decode($envelope['payload']), true);
    expect($payload['type'])->toBe('backup.restore')->and($payload['args']['restore_id'])->toBe($restore->id);

    // one restore command at a time
    $this->actingAs($user)->post($url, ['shop_name' => 'Nemis Cafe'])->assertSessionHas('error');
    expect(AgentCommand::where('type', 'backup.restore')->count())->toBe(1);
});

test('a restore that is not ready cannot be sent', function () {
    [$instance, $restore] = srReadyRestore();
    $restore->update(['status' => 'building']);

    $this->actingAs(User::factory()->create())
        ->post("/app-instances/{$instance->id}/backup/restores/{$restore->id}/send", ['shop_name' => 'Nemis Cafe'])
        ->assertSessionHas('error');
    expect(AgentCommand::where('type', 'backup.restore')->count())->toBe(0);
});

test('when backup.restore finishes succeeded the epoch becomes the command id and the restore is restored', function () {
    [$instance, $restore, $key] = srReadyRestore();
    $this->actingAs(User::factory()->create())
        ->post("/app-instances/{$instance->id}/backup/restores/{$restore->id}/send", ['shop_name' => 'Nemis Cafe']);
    $command = AgentCommand::where('type', 'backup.restore')->firstOrFail();

    $at = now()->utc()->format('Y-m-d\TH:i:s\Z');
    $events = [
        ['seq' => 1, 'type' => 'accepted', 'at' => $at, 'data' => []],
        ['seq' => 2, 'type' => 'finished', 'at' => $at, 'data' => ['status' => 'succeeded', 'exit_code' => 0, 'duration_ms' => 1000, 'message' => '']],
    ];
    $this->postJson("/api/agent/v1/commands/{$command->id}/events", ['events' => $events], $this->bearer($key))->assertOk();

    expect($command->fresh()->status)->toBe(CommandStatus::Succeeded)
        ->and(BackupSetting::first()->epoch)->toBe($command->id)
        ->and($restore->fresh()->status)->toBe('restored')->and($restore->fresh()->restored_at)->not->toBeNull();
});

test('commandFinished marks restored on success and returns the file to ready on failure', function () {
    [$instance, $restore] = srReadyRestore();
    $dispatcher = app(\App\Services\Agent\CommandDispatcher::class);
    $ok = $dispatcher->dispatch($instance, 'backup.restore', null, ['restore_id' => $restore->id]);
    $ok->forceFill(['status' => CommandStatus::Succeeded])->save();
    $restore->update(['status' => 'sent', 'command_id' => $ok->id]);

    app(\App\Services\Backup\RestoreManager::class)->commandFinished($ok);
    expect(BackupSetting::first()->epoch)->toBe($ok->id)->and($restore->fresh()->status)->toBe('restored');

    $bad = $dispatcher->dispatch($instance, 'backup.restore', null, ['restore_id' => $restore->id]);
    $bad->forceFill(['status' => CommandStatus::Failed, 'message' => 'import failed'])->save();
    $restore->refresh()->update(['status' => 'sent', 'command_id' => $bad->id]);
    BackupSetting::query()->update(['epoch' => 'keep']);

    app(\App\Services\Backup\RestoreManager::class)->commandFinished($bad);
    expect(BackupSetting::first()->epoch)->toBe('keep')->and($restore->fresh()->status)->toBe('ready')->and($restore->fresh()->error)->toBe('import failed');
});
