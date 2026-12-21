<?php

use App\Enums\CommandStatus;
use App\Events\BackupStatusUpdated;
use App\Jobs\ShadowApply;
use App\Models\AgentCommand;
use App\Models\AppInstance;
use App\Models\BackupFull;
use App\Models\BackupPiece;
use App\Models\BackupSetting;
use App\Models\BackupVerification;
use App\Models\User;
use App\Services\Backup\BackupVerifier;
use App\Services\Backup\ShadowDatabase;
use Illuminate\Console\Scheduling\Schedule;
use Illuminate\Process\PendingProcess;
use Illuminate\Support\Facades\Bus;
use Illuminate\Support\Facades\Event;
use Illuminate\Support\Facades\Process;

beforeEach(function () {
    $this->backupRoot = sys_get_temp_dir().'/backup-vf-test-'.uniqid();
    config(['agent.backup_root' => $this->backupRoot]);
    Event::fake([BackupStatusUpdated::class]);
});

afterEach(function () {
    if (is_dir($this->backupRoot)) {
        exec('rm -rf '.escapeshellarg($this->backupRoot));
    }
});

function vfShadowOn(): void
{
    config(['agent.shadow.username' => 'shadow', 'agent.shadow.password' => 'pw', 'agent.shadow.socket' => null]);
}

function vfLine(PendingProcess $process): string
{
    $command = $process->command;

    return is_array($command) ? implode(' ', $command) : (string) $command;
}

/** Instance with a shadow built from copy binlog.000010 and pieces 1..3 = files 10, 11, 12 (none applied yet). */
function vfShadowShop(): AppInstance
{
    $instance = AppInstance::factory()->create(['app_id' => 'Nemis-1', 'app_name' => 'Nemis Cafe']);
    $setting = BackupSetting::create([
        'app_instance_id' => $instance->id, 'enabled' => true, 'interval_minutes' => 30, 'epoch' => 'e1', 'enabled_at' => now(),
    ]);

    $path = 'Nemis-1/e1/fulls/base.sql.gz';
    @mkdir(dirname(test()->backupRoot.'/'.$path), 0777, true);
    file_put_contents(test()->backupRoot.'/'.$path, gzencode('x'));

    $full = BackupFull::create([
        'app_instance_id' => $instance->id, 'epoch' => 'e1', 'kind' => 'db', 'status' => 'complete', 'size' => 1,
        'sha256' => str_repeat('c', 64), 'chunk_size' => 1, 'chunks' => 1, 'binlog_file' => 'binlog.000010', 'binlog_pos' => 389,
        'gtid_pos' => '[0-1-50]', 'made_at' => now()->subDay(), 'received_at' => now()->subDay(), 'path' => $path,
    ]);

    foreach ([[1, 'binlog.000010'], [2, 'binlog.000011'], [3, 'binlog.000012']] as [$seq, $file]) {
        $piecePath = "Nemis-1/e1/pieces/{$seq}.gz";
        @mkdir(dirname(test()->backupRoot.'/'.$piecePath), 0777, true);
        file_put_contents(test()->backupRoot.'/'.$piecePath, gzencode("binlog-{$seq}"));
        BackupPiece::create([
            'app_instance_id' => $instance->id, 'epoch' => 'e1', 'seq' => $seq, 'binlog_file' => $file,
            'gtid_from' => '[0-1-'.(50 + $seq - 1).']', 'gtid_to' => '[0-1-'.(50 + $seq).']',
            'sha256' => str_repeat('a', 64), 'chain' => str_repeat('b', 64), 'size' => 1, 'raw_size' => 1,
            'path' => $piecePath, 'received_at' => now(),
        ]);
    }

    $setting->update(['shadow_state' => 'behind', 'shadow_base_full_id' => $full->id, 'shadow_next_seq' => 1]);

    return $instance->fresh();
}

/** @param array<string, array{rows: int, crc: int}> $tables */
function vfCheck(AppInstance $instance, string $file, array $tables, array $extra = []): BackupVerification
{
    return BackupVerification::create($extra + [
        'app_instance_id' => $instance->id, 'command_id' => (string) \Illuminate\Support\Str::uuid(), 'epoch' => 'e1',
        'snapshot_file' => $file, 'taken_at' => now(), 'duration_ms' => 100, 'shop_result' => $tables, 'status' => 'waiting_shadow',
    ]);
}

/**
 * Fake the shadow MariaDB. Piece replays succeed; the listing returns $columns, the fingerprint script $fingerprints.
 * Every call is appended to $log as binlog | listing | fingerprint.
 *
 * @param  list<string>  $log
 */
function vfFakeShadow(array &$log, string $listing, string $fingerprints, ?array &$inputs = null): void
{
    $inputs ??= [];

    Process::fake(function (PendingProcess $p) use (&$log, $listing, $fingerprints, &$inputs) {
        if (str_contains(vfLine($p), '--rewrite-db=')) {
            $log[] = 'binlog';

            return Process::result('');
        }

        $input = (string) $p->input;

        if (str_contains($input, 'information_schema')) {
            $log[] = 'listing';
            $inputs['listing'] = $input;

            return Process::result($listing);
        }

        $log[] = 'fingerprint';
        $inputs['fingerprint'] = $input;

        return Process::result($fingerprints);
    });
}

const VF_LISTING = "extra\tid\tint\nitems\tid\tint\nitems\tb\tblob\norders\tid\tint\norders\tname\tvarchar\n";

// ---- issuing ----------------------------------------------------------------------------------------------

function vfActiveShop(array $heartbeatState = ['state' => 'active', 'enabled' => true]): array
{
    [$instance, $agent, $key] = test()->enrolledAgent(['app_id' => 'nemis']);
    $agent->update(['last_status' => ['backup' => $heartbeatState], 'last_heartbeat_at' => now()]);
    BackupSetting::create([
        'app_instance_id' => $instance->id, 'enabled' => true, 'interval_minutes' => 30, 'epoch' => 'e1', 'enabled_at' => now(), 'shadow_state' => 'in_sync',
    ]);

    return [$instance->fresh(), $agent, $key];
}

test('the nightly check is scheduled at the configured hour in Cairo time', function () {
    $event = collect(app(Schedule::class)->events())->first(fn ($e) => str_contains((string) $e->command, 'backup:verify'));

    expect($event)->not->toBeNull()
        ->and($event->expression)->toBe('0 2 * * *')
        ->and((string) $event->timezone)->toBe('Africa/Cairo');
    expect(config('agent.backup.verify_hour'))->toBe(2);

    $alerts = collect(app(Schedule::class)->events())->first(fn ($e) => str_contains((string) $e->command, 'backup:alerts'));
    expect($alerts->expression)->toBe('*/5 * * * *');
});

test('backup:verify issues backup.verify with a 12 hour expiry to every eligible shop only', function () {
    vfShadowOn();
    [$active] = vfActiveShop();

    // not eligible: shadow off for it, heartbeat state not active, switched off, inactive, already has one waiting
    [$a] = $this->enrolledAgent(['app_id' => 'shadow-off']);
    $a->agent->update(['last_status' => ['backup' => ['state' => 'active']]]);
    BackupSetting::create(['app_instance_id' => $a->id, 'enabled' => true, 'epoch' => 'e', 'enabled_at' => now(), 'shadow_state' => 'off']);

    [$b] = $this->enrolledAgent(['app_id' => 'not-active']);
    $b->agent->update(['last_status' => ['backup' => ['state' => 'needs_restart']]]);
    BackupSetting::create(['app_instance_id' => $b->id, 'enabled' => true, 'epoch' => 'e', 'enabled_at' => now(), 'shadow_state' => 'in_sync']);

    [$c] = $this->enrolledAgent(['app_id' => 'disabled', 'is_active' => false]);
    $c->agent->update(['last_status' => ['backup' => ['state' => 'active']]]);
    BackupSetting::create(['app_instance_id' => $c->id, 'enabled' => true, 'epoch' => 'e', 'enabled_at' => now(), 'shadow_state' => 'in_sync']);

    [$d] = $this->enrolledAgent(['app_id' => 'busy']);
    $d->agent->update(['last_status' => ['backup' => ['state' => 'active']]]);
    BackupSetting::create(['app_instance_id' => $d->id, 'enabled' => true, 'epoch' => 'e', 'enabled_at' => now(), 'shadow_state' => 'behind']);
    app(\App\Services\Agent\CommandDispatcher::class)->dispatch($d, 'backup.verify');

    $this->artisan('backup:verify')->assertSuccessful()->expectsOutputToContain('Issued backup.verify to 1 shop(s)');

    $commands = AgentCommand::where('type', 'backup.verify')->get();
    expect($commands)->toHaveCount(2); // the active shop's and the pre-existing one of the busy shop
    $mine = $commands->firstWhere('app_instance_id', $active->id);
    expect($mine->status)->toBe(CommandStatus::Queued)->and($mine->args)->toBe([])
        ->and((int) $mine->issued_at->diffInHours($mine->expires_at))->toBe(12);

    $this->artisan('backup:verify')->expectsOutputToContain('Issued backup.verify to 0 shop(s)'); // never twice while one waits
    expect(AgentCommand::where('type', 'backup.verify')->count())->toBe(2);
});

test('backup:verify does nothing while the shadow feature is off', function () {
    [$instance] = vfActiveShop();

    $this->artisan('backup:verify')->expectsOutputToContain('0 shop(s)');
    expect(AgentCommand::count())->toBe(0);
});

test('the button issues the check, needs backup on and the shadow, and is signed for the agent', function () {
    [$instance, , $key] = vfActiveShop();
    $user = User::factory()->create();
    $url = "/app-instances/{$instance->id}/backup/verify";

    $this->post($url)->assertRedirect('/login');
    $this->actingAs($user)->post($url)->assertSessionHas('error'); // shadow off

    vfShadowOn();
    $this->actingAs($user)->post($url)->assertSessionHas('success');
    $command = AgentCommand::where('type', 'backup.verify')->firstOrFail();
    expect($command->issued_by)->toBe($user->id)->and((int) $command->issued_at->diffInHours($command->expires_at))->toBe(12);

    $this->actingAs($user)->post($url); // second click reuses the waiting command
    expect(AgentCommand::where('type', 'backup.verify')->count())->toBe(1);

    $envelope = $this->getJson('/api/agent/v1/commands/next', $this->bearer($key))->assertOk()->json();
    expect(json_decode(base64_decode($envelope['payload']), true)['type'])->toBe('backup.verify');

    BackupSetting::query()->update(['enabled' => false]);
    $this->actingAs($user)->post($url)->assertSessionHas('error');
});

// ---- the finished event -------------------------------------------------------------------------------------

function vfFinish(string $key, AgentCommand $command, array $data, string $status = 'succeeded'): void
{
    test()->postJson("/api/agent/v1/commands/{$command->id}/events", ['events' => [
        ['seq' => 1, 'type' => 'accepted', 'at' => '2026-12-19T00:00:00Z', 'data' => []],
        ['seq' => 2, 'type' => 'finished', 'at' => '2026-12-19T00:00:09Z', 'data' => ['status' => $status, 'exit_code' => 0, 'message' => ''] + $data],
    ]], test()->bearer($key))->assertOk();
}

function vfVerifyData(): array
{
    return ['verify' => [
        'snapshot_file' => 'binlog.000412', 'taken_at' => '2026-12-19T00:00:04Z', 'duration_ms' => 8300,
        'tables' => ['orders' => ['rows' => 19512, 'crc' => 3141592653], 'order_items' => ['rows' => 80211, 'crc' => 27182818]],
    ]];
}

test('finished.data.verify is stored as a waiting verification and queues the shadow apply once', function () {
    Bus::fake([ShadowApply::class]);
    vfShadowOn();
    [$instance, , $key] = vfActiveShop();
    $command = app(\App\Services\Backup\BackupManager::class)->verify($instance);

    vfFinish($key, $command, vfVerifyData());

    $check = BackupVerification::firstOrFail();
    expect($check->status)->toBe('waiting_shadow')->and($check->command_id)->toBe($command->id)->and($check->epoch)->toBe('e1')
        ->and($check->snapshot_file)->toBe('binlog.000412')->and($check->duration_ms)->toBe(8300)
        ->and($check->taken_at->toIso8601String())->toBe('2026-12-19T00:00:04+00:00')
        ->and($check->shop_result)->toBe(['orders' => ['rows' => 19512, 'crc' => 3141592653], 'order_items' => ['rows' => 80211, 'crc' => 27182818]]);
    Bus::assertDispatched(ShadowApply::class, fn ($job) => $job->instanceId === $instance->id && $job->queue === 'backup');

    // the same batch again (a resend after a lost response) stores nothing new
    vfFinish($key, $command, vfVerifyData());
    expect(BackupVerification::count())->toBe(1);
    Bus::assertDispatchedTimes(ShadowApply::class, 1);
});

test('a failed verify command or a result without verify stores nothing', function () {
    Bus::fake([ShadowApply::class]);
    vfShadowOn();
    [$instance, , $key] = vfActiveShop();
    $manager = app(\App\Services\Backup\BackupManager::class);

    vfFinish($key, $manager->verify($instance), vfVerifyData(), 'failed');
    expect(BackupVerification::count())->toBe(0);

    AgentCommand::query()->update(['status' => 'expired']);
    vfFinish($key, $manager->verify($instance), []);
    expect(BackupVerification::count())->toBe(0);
});

test('a result that arrives while the shadow is in error or off is an error at once', function () {
    Bus::fake([ShadowApply::class]);
    [$instance, , $key] = vfActiveShop();
    $manager = app(\App\Services\Backup\BackupManager::class);

    vfFinish($key, $manager->verify($instance), vfVerifyData());
    expect(BackupVerification::firstOrFail()->status)->toBe('error')->and(BackupVerification::first()->error)->toContain('غير مفعّلة');

    vfShadowOn();
    BackupVerification::query()->delete();
    AgentCommand::query()->update(['status' => 'expired']);
    BackupSetting::query()->update(['shadow_state' => 'error', 'shadow_error' => 'boom']);
    vfFinish($key, $manager->verify($instance), vfVerifyData());
    expect(BackupVerification::firstOrFail()->status)->toBe('error')->and(BackupVerification::first()->error)->toContain('boom');
    Bus::assertNotDispatched(ShadowApply::class);
});

test('an incomplete result is an error', function () {
    Bus::fake([ShadowApply::class]);
    vfShadowOn();
    [$instance, , $key] = vfActiveShop();

    vfFinish($key, app(\App\Services\Backup\BackupManager::class)->verify($instance), ['verify' => ['snapshot_file' => '../x', 'tables' => []]]);

    expect(BackupVerification::firstOrFail()->status)->toBe('error');
});

// ---- the comparison inside ShadowApply ------------------------------------------------------------------------

test('a match is decided exactly before the piece that starts at the snapshot file is applied', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    $log = [];
    vfFakeShadow($log, VF_LISTING, "0\t1\t9\n1\t2\t5\n2\t3\t111\n", $inputs);
    $check = vfCheck($instance, 'binlog.000012', [
        'extra' => ['rows' => 1, 'crc' => 9], 'items' => ['rows' => 2, 'crc' => 5], 'orders' => ['rows' => 3, 'crc' => 111],
    ]);

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect($log)->toBe(['binlog', 'binlog', 'listing', 'fingerprint', 'binlog']); // pieces 1 and 2, compare, then piece 3
    $check->refresh();
    expect($check->status)->toBe('match')->and($check->differing)->toBe([])->and($check->checked_at)->not->toBeNull();
    expect(BackupSetting::first()->shadow_applied_seq)->toBe(3)->and(BackupSetting::first()->shadow_state)->toBe('in_sync');
    Event::assertDispatched(BackupStatusUpdated::class, fn ($e) => $e->backup['verify']['last']['status'] === 'match');
});

test('the shadow side uses the agent expression in one consistent snapshot transaction', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    $log = [];
    $inputs = [];
    vfFakeShadow($log, VF_LISTING, "0\t1\t9\n1\t2\t5\n2\t3\t111\n", $inputs);
    vfCheck($instance, 'binlog.000012', ['orders' => ['rows' => 3, 'crc' => 111]]);

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect($inputs['listing'])->toContain("TABLE_SCHEMA = 'shadow_nemis_1'")->toContain("TABLE_TYPE = 'BASE TABLE'")->toContain('ORDER BY t.TABLE_NAME, c.ORDINAL_POSITION');

    $sql = $inputs['fingerprint'];
    expect(substr_count($sql, 'START TRANSACTION WITH CONSISTENT SNAPSHOT'))->toBe(1)->and(substr_count($sql, 'COMMIT'))->toBe(1)
        ->and(strpos($sql, 'START TRANSACTION'))->toBeLessThan(strpos($sql, 'SELECT 0,'))
        ->and(strpos($sql, 'SELECT 2,'))->toBeLessThan(strpos($sql, 'COMMIT'));
    expect($sql)->toContain("SELECT 0, COUNT(*), COALESCE(BIT_XOR(CRC32(CONCAT_WS('#', IFNULL(CAST(`id` AS CHAR CHARACTER SET utf8mb4), _utf8mb4 0x5C4E)))), 0) FROM `shadow_nemis_1`.`extra`")
        ->toContain("IFNULL(HEX(`b`), _utf8mb4 0x5C4E)")
        ->toContain("IFNULL(CAST(`name` AS CHAR CHARACTER SET utf8mb4), _utf8mb4 0x5C4E)")
        ->toContain('FROM `shadow_nemis_1`.`orders`')
        ->toContain("REPLACE(@@sql_mode, 'NO_BACKSLASH_ESCAPES', '')");
    // tables in name order: extra (0), items (1), orders (2); columns in listing (ORDINAL_POSITION) order
    expect(strpos($sql, '`extra`'))->toBeLessThan(strpos($sql, '`items`'))->and(strpos($sql, '`items`'))->toBeLessThan(strpos($sql, '`orders`'))
        ->and(strpos($sql, 'IFNULL(CAST(`id`', strpos($sql, 'SELECT 2,')))->toBeLessThan(strpos($sql, 'IFNULL(CAST(`name`'));
});

test('a mismatch lists differing tables, including a table missing on either side', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    $log = [];
    vfFakeShadow($log, VF_LISTING, "0\t1\t9\n1\t2\t5\n2\t4\t111\n");
    $check = vfCheck($instance, 'binlog.000012', [
        'gone' => ['rows' => 7, 'crc' => 70], 'items' => ['rows' => 2, 'crc' => 5], 'orders' => ['rows' => 3, 'crc' => 111],
    ]);

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    $check->refresh();
    expect($check->status)->toBe('mismatch')->and($check->differing)->toBe([
        ['table' => 'extra', 'shop_rows' => null, 'shadow_rows' => 1, 'shop_crc' => null, 'shadow_crc' => 9],
        ['table' => 'gone', 'shop_rows' => 7, 'shadow_rows' => null, 'shop_crc' => 70, 'shadow_crc' => null],
        ['table' => 'orders', 'shop_rows' => 3, 'shadow_rows' => 4, 'shop_crc' => 111, 'shadow_crc' => 111],
    ]);
    expect(BackupSetting::first()->shadow_state)->toBe('in_sync'); // the shadow itself is fine
});

test('a same-row-count difference in content is a mismatch by crc', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    $log = [];
    vfFakeShadow($log, "orders\tid\tint\n", "0\t3\t112\n");
    $check = vfCheck($instance, 'binlog.000012', ['orders' => ['rows' => 3, 'crc' => 111]]);

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect($check->fresh()->status)->toBe('mismatch')->and($check->fresh()->differing[0])->toMatchArray(['table' => 'orders', 'shop_crc' => 111, 'shadow_crc' => 112]);
});

test('when the piece at the snapshot is not stored yet but every earlier piece is applied the comparison still runs', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    $log = [];
    vfFakeShadow($log, "orders\tid\tint\n", "0\t3\t111\n");
    $check = vfCheck($instance, 'binlog.000013', ['orders' => ['rows' => 3, 'crc' => 111]]); // piece 13 does not exist

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect($log)->toBe(['binlog', 'binlog', 'binlog', 'listing', 'fingerprint'])->and($check->fresh()->status)->toBe('match');
});

test('the check keeps waiting while the piece just before its snapshot file is missing', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    $log = [];
    vfFakeShadow($log, "orders\tid\tint\n", "0\t3\t111\n");
    $check = vfCheck($instance, 'binlog.000014', ['orders' => ['rows' => 3, 'crc' => 111]]); // pieces end at 12, 13 is missing

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect($log)->toBe(['binlog', 'binlog', 'binlog'])->and($check->fresh()->status)->toBe('waiting_shadow');

    // piece 13 arrives, then 14: the comparison happens before piece 14 is applied
    foreach ([[4, 'binlog.000013'], [5, 'binlog.000014']] as [$seq, $file]) {
        BackupPiece::create([
            'app_instance_id' => $instance->id, 'epoch' => 'e1', 'seq' => $seq, 'binlog_file' => $file, 'gtid_from' => '', 'gtid_to' => '',
            'sha256' => str_repeat('a', 64), 'chain' => str_repeat('b', 64), 'size' => 1, 'raw_size' => 1, 'path' => 'Nemis-1/e1/pieces/1.gz', 'received_at' => now(),
        ]);
    }
    $log = [];
    vfFakeShadow($log, "orders\tid\tint\n", "0\t3\t111\n");

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect($log)->toBe(['binlog', 'listing', 'fingerprint', 'binlog'])->and($check->fresh()->status)->toBe('match');
});

test('a snapshot at the first file of the base copy is compared before anything is applied', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    $log = [];
    vfFakeShadow($log, "orders\tid\tint\n", "0\t3\t111\n");
    $check = vfCheck($instance, 'binlog.000010', ['orders' => ['rows' => 3, 'crc' => 111]]);

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect(array_slice($log, 0, 2))->toBe(['listing', 'fingerprint'])->and($check->fresh()->status)->toBe('match');
});

test('error rule: the snapshot is older than the base copy', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    $log = [];
    vfFakeShadow($log, VF_LISTING, '');
    $check = vfCheck($instance, 'binlog.000009', ['orders' => ['rows' => 3, 'crc' => 111]]);

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect($check->fresh()->status)->toBe('error')->and($check->fresh()->error)->toContain('أقدم من النسخة الكاملة')
        ->and($log)->toBe(['binlog', 'binlog', 'binlog']);
});

test('error rule: the epoch changed after the snapshot', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    $log = [];
    vfFakeShadow($log, VF_LISTING, '');
    $check = vfCheck($instance, 'binlog.000012', ['orders' => ['rows' => 3, 'crc' => 111]], ['epoch' => 'older-epoch']);

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect($check->fresh()->status)->toBe('error')->and($check->fresh()->error)->toContain('حقبة');
});

test('a check of the current epoch waits while the shadow still follows an older epoch', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    BackupSetting::query()->update(['epoch' => 'e2']);
    $log = [];
    vfFakeShadow($log, VF_LISTING, '');
    $check = vfCheck($instance, 'binlog.000012', ['orders' => ['rows' => 3, 'crc' => 111]], ['epoch' => 'e2']);

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect($check->fresh()->status)->toBe('waiting_shadow');
});

test('error rule: the shadow already passed the snapshot', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    BackupSetting::query()->update(['shadow_next_seq' => 3, 'shadow_applied_seq' => 2]);
    $log = [];
    vfFakeShadow($log, VF_LISTING, '');
    $check = vfCheck($instance, 'binlog.000011', ['orders' => ['rows' => 3, 'crc' => 111]]); // piece 2 = file 11 is applied

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect($check->fresh()->status)->toBe('error')->and($check->fresh()->error)->toContain('تجاوزت');
});

test('error rule: a shadow error turns the waiting checks into errors', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    Process::fake(['*' => Process::result('', 'ERROR 1146 no table', 1)]);
    $check = vfCheck($instance, 'binlog.000012', ['orders' => ['rows' => 3, 'crc' => 111]]);

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect(BackupSetting::first()->shadow_state)->toBe('error')
        ->and($check->fresh()->status)->toBe('error')->and($check->fresh()->error)->toContain('قاعدة الظل في حالة خطأ')->toContain('no table');
});

test('error rule: waiting longer than 24 hours', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    $log = [];
    vfFakeShadow($log, VF_LISTING, '');
    $old = vfCheck($instance, 'binlog.000014', ['orders' => ['rows' => 3, 'crc' => 111]]);
    $old->forceFill(['created_at' => now()->subHours(25)])->save();
    $fresh = vfCheck($instance, 'binlog.000014', ['orders' => ['rows' => 3, 'crc' => 111]]);

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect($old->fresh()->status)->toBe('error')->and($old->fresh()->error)->toContain('24 ساعة')->and($fresh->fresh()->status)->toBe('waiting_shadow');

    $fresh->forceFill(['created_at' => now()->subHours(30)])->save();
    expect(app(BackupVerifier::class)->expireStale())->toBe(1)->and($fresh->fresh()->status)->toBe('error');
});

test('a failing fingerprint query is an error of the check, not of the shadow', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    Process::fake(function (PendingProcess $p) {
        return str_contains(vfLine($p), '--rewrite-db=') ? Process::result('') : Process::result('', 'ERROR 2002 cannot connect', 1);
    });
    $check = vfCheck($instance, 'binlog.000012', ['orders' => ['rows' => 3, 'crc' => 111]]);

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class));

    expect($check->fresh()->status)->toBe('error')->and($check->fresh()->error)->toContain('cannot connect')
        ->and(BackupSetting::first()->shadow_state)->toBe('in_sync')->and(BackupSetting::first()->shadow_applied_seq)->toBe(3);
});

test('the comparison runs under the per-instance lock the job takes', function () {
    vfShadowOn();
    $instance = vfShadowShop();
    $log = [];
    vfFakeShadow($log, "orders\tid\tint\n", "0\t3\t111\n");
    $check = vfCheck($instance, 'binlog.000012', ['orders' => ['rows' => 3, 'crc' => 111]]);
    $lock = \Illuminate\Support\Facades\Cache::lock(ShadowDatabase::lockKey($instance->id), 60);
    expect($lock->get())->toBeTrue();

    (new ShadowApply($instance->id))->handle(app(ShadowDatabase::class)); // lock taken elsewhere: nothing runs

    expect($log)->toBe([])->and($check->fresh()->status)->toBe('waiting_shadow');
    $lock->release();
});

test('the card data has the last check and a 14 day history, and head carries last_verify', function () {
    $this->withoutVite();
    [$instance, , $key] = vfActiveShop();
    $this->getJson('/api/agent/v1/backup/head', $this->bearer($key))->assertOk()->assertJsonPath('last_verify', null);

    $old = vfCheck($instance, 'binlog.000001', ['a' => ['rows' => 1, 'crc' => 1]], ['status' => 'match', 'checked_at' => now()->subDays(20)]);
    $old->forceFill(['created_at' => now()->subDays(20)])->save();
    vfCheck($instance, 'binlog.000002', ['a' => ['rows' => 1, 'crc' => 1]], ['status' => 'match', 'checked_at' => now()->subDays(2)]);
    $last = vfCheck($instance, 'binlog.000003', ['a' => ['rows' => 1, 'crc' => 1], 'b' => ['rows' => 1, 'crc' => 1]], [
        'status' => 'mismatch', 'checked_at' => now()->subHour(),
        'differing' => [['table' => 'b', 'shop_rows' => 1, 'shadow_rows' => 2, 'shop_crc' => 1, 'shadow_crc' => 1]],
    ]);

    $this->getJson('/api/agent/v1/backup/head', $this->bearer($key))->assertOk()
        ->assertJsonPath('last_verify.status', 'mismatch')->assertJsonPath('last_verify.mismatched_tables', ['b'])
        ->assertJsonPath('last_verify.at', $last->checked_at->toIso8601String());

    $this->actingAs(User::factory()->create())->get("/app-instances/{$instance->id}")->assertInertia(fn ($p) => $p
        ->where('backup.verify.last.status', 'mismatch')
        ->where('backup.verify.last.differing.0.table', 'b')
        ->has('backup.verify.history', 2)); // the 20 day old check is outside the window
});

test('the command history shows who asked from the POS', function () {
    [$instance] = vfActiveShop();
    $command = app(\App\Services\Agent\CommandDispatcher::class)->dispatch($instance, 'backup.now', null, [], 'أحمد');

    expect($command->summary()['issued_by_label'])->toBe('أحمد')->and($command->fresh()->issued_by_label)->toBe('أحمد');
});

// ---- requests from the shop's POS -----------------------------------------------------------------------------------

test('the POS request endpoint needs the agent key', function () {
    $this->postJson('/api/agent/v1/backup/requests', ['action' => 'now'])->assertUnauthorized();
});

test('the POS can enable backup: same manager, the existing full copy schedule and the POS user as label', function () {
    [$instance, , $key] = $this->enrolledAgent();
    BackupSetting::create(['app_instance_id' => $instance->id, 'enabled' => false, 'interval_minutes' => 30, 'full_every_days' => 3, 'full_hour' => 5]);

    $response = $this->postJson('/api/agent/v1/backup/requests', ['action' => 'enable', 'interval_minutes' => 15, 'by' => "  سارة\n"], $this->bearer($key))
        ->assertCreated();

    $command = AgentCommand::findOrFail($response->json('command_id'));
    expect($command->type)->toBe('backup.enable')->and($command->args)->toBe(['interval_minutes' => 15, 'full_every_days' => 3, 'full_hour' => 5])
        ->and($command->issued_by)->toBeNull()->and($command->issued_by_label)->toBe('سارة');
    $setting = BackupSetting::firstOrFail();
    expect($setting->enabled)->toBeTrue()->and($setting->epoch)->toBe($command->id)->and($setting->interval_minutes)->toBe(15);

    // same pending command again: busy
    $this->postJson('/api/agent/v1/backup/requests', ['action' => 'enable', 'interval_minutes' => 15], $this->bearer($key))
        ->assertStatus(409)->assertExactJson(['error' => 'busy']);
});

test('the POS can disable, back up now and verify; each is busy while an identical command waits', function () {
    vfShadowOn();
    [$instance, , $key] = vfActiveShop();

    foreach (['now' => 'backup.now', 'verify' => 'backup.verify', 'disable' => 'backup.disable'] as $action => $type) {
        $id = $this->postJson('/api/agent/v1/backup/requests', ['action' => $action, 'by' => 'منى'], $this->bearer($key))
            ->assertCreated()->json('command_id');

        $command = AgentCommand::findOrFail($id);
        expect($command->type)->toBe($type)->and($command->issued_by_label)->toBe('منى')->and($command->status)->toBe(CommandStatus::Queued);

        $this->postJson('/api/agent/v1/backup/requests', ['action' => $action], $this->bearer($key))->assertStatus(409)->assertJson(['error' => 'busy']);
    }

    expect(BackupSetting::first()->enabled)->toBeFalse();
});

test('a command that is already running is not busy: the request returns it', function () {
    [$instance, , $key] = vfActiveShop();
    $id = $this->postJson('/api/agent/v1/backup/requests', ['action' => 'now'], $this->bearer($key))->json('command_id');
    AgentCommand::whereKey($id)->update(['status' => 'running']);

    $this->postJson('/api/agent/v1/backup/requests', ['action' => 'now'], $this->bearer($key))->assertCreated()->assertJson(['command_id' => $id]);
    expect(AgentCommand::count())->toBe(1);
});

test('a bad action or interval is a 422, also without an Accept header', function () {
    [, , $key] = $this->enrolledAgent();

    $this->postJson('/api/agent/v1/backup/requests', ['action' => 'explode'], $this->bearer($key))->assertStatus(422);
    $this->postJson('/api/agent/v1/backup/requests', [], $this->bearer($key))->assertStatus(422);
    $this->postJson('/api/agent/v1/backup/requests', ['action' => 'enable', 'interval_minutes' => 7], $this->bearer($key))->assertStatus(422);
    $this->call('POST', '/api/agent/v1/backup/requests', [], [], [], $this->transformHeadersToServerVars($this->bearer($key)) + ['CONTENT_TYPE' => 'application/json'], '{"action":"nope"}')
        ->assertStatus(422)->assertJson(['error' => 'validation_failed']);
    expect(AgentCommand::count())->toBe(0);
});

test('now and verify are refused while backup is off, and verify while the shadow is off', function () {
    [$instance, , $key] = $this->enrolledAgent();

    $this->postJson('/api/agent/v1/backup/requests', ['action' => 'now'], $this->bearer($key))->assertStatus(422)->assertJson(['error' => 'backup_not_enabled']);

    BackupSetting::create(['app_instance_id' => $instance->id, 'enabled' => true, 'epoch' => 'e']);
    $this->postJson('/api/agent/v1/backup/requests', ['action' => 'verify'], $this->bearer($key))->assertStatus(422)->assertJson(['error' => 'shadow_off']);
    expect(AgentCommand::count())->toBe(0);
});

test('a request cannot touch another shop', function () {
    [$mine, , $key] = $this->enrolledAgent(['app_id' => 'mine']);
    $other = AppInstance::factory()->create();
    BackupSetting::create(['app_instance_id' => $mine->id, 'enabled' => true, 'epoch' => 'e']);
    BackupSetting::create(['app_instance_id' => $other->id, 'enabled' => true, 'epoch' => 'e']);

    $id = $this->postJson('/api/agent/v1/backup/requests', ['action' => 'now'], $this->bearer($key))->json('command_id');

    expect(AgentCommand::findOrFail($id)->app_instance_id)->toBe($mine->id);
});
