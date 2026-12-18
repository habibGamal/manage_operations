<?php

use App\Enums\CommandStatus;
use App\Events\AgentStatusUpdated;
use App\Events\BackupStatusUpdated;
use App\Events\CommandStatusChanged;
use App\Models\AgentCommand;
use App\Models\BackupPiece;
use App\Models\BackupSetting;
use App\Models\User;
use App\Services\Agent\AgentPresence;
use Illuminate\Support\Facades\Event;

beforeEach(function () {
    Event::fake([BackupStatusUpdated::class, CommandStatusChanged::class, AgentStatusUpdated::class]);
});

function heartbeatBody(array $backup, array $extra = []): array
{
    return array_merge(['state' => 'idle', 'mariadb' => 'up', 'backup' => $backup], $extra);
}

test('enabling backup sets the epoch to the command id and enables it at once', function () {
    [$instance] = $this->enrolledAgent();
    $user = User::factory()->create();

    $this->actingAs($user)
        ->post("/app-instances/{$instance->id}/backup/enable", ['interval_minutes' => 15])
        ->assertRedirect()->assertSessionHas('success');

    $command = AgentCommand::where('type', 'backup.enable')->firstOrFail();
    expect($command->args)->toBe(['interval_minutes' => 15, 'full_every_days' => 7, 'full_hour' => 3])
        ->and($command->status)->toBe(CommandStatus::Queued)
        ->and($command->issued_by)->toBe($user->id);

    $setting = BackupSetting::firstOrFail();
    expect($setting->enabled)->toBeTrue()
        ->and($setting->epoch)->toBe($command->id)
        ->and($setting->interval_minutes)->toBe(15)
        ->and($setting->enabled_by)->toBe($user->id)
        ->and($setting->enabled_at)->not->toBeNull();

    Event::assertDispatched(BackupStatusUpdated::class, fn ($e) => $e->backup['enabled'] === true && $e->backup['epoch'] === $command->id);
});

test('the enable command is signed and delivered with its interval', function () {
    [$instance, , $key] = $this->enrolledAgent();
    $this->actingAs(User::factory()->create())->post("/app-instances/{$instance->id}/backup/enable", ['interval_minutes' => 30]);

    $envelope = $this->getJson('/api/agent/v1/commands/next', $this->bearer($key))->assertOk()->json();
    $payload = json_decode(base64_decode($envelope['payload']), true);

    expect($payload['type'])->toBe('backup.enable')
        ->and($payload['args'])->toBe(['interval_minutes' => 30, 'full_every_days' => 7, 'full_hour' => 3])
        ->and($payload['id'])->toBe(BackupSetting::firstOrFail()->epoch);
});

test('enabling twice with the same interval reuses the pending command, a new interval starts a new epoch', function () {
    [$instance] = $this->enrolledAgent();
    $user = User::factory()->create();

    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/enable", ['interval_minutes' => 30]);
    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/enable", ['interval_minutes' => 30]);
    expect(AgentCommand::count())->toBe(1);

    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/enable", ['interval_minutes' => 60]);
    expect(AgentCommand::count())->toBe(2)
        ->and(BackupSetting::firstOrFail()->epoch)->toBe(AgentCommand::where('args->interval_minutes', 60)->firstOrFail()->id);
});

test('only 15, 30 and 60 minutes are accepted', function () {
    [$instance] = $this->enrolledAgent();

    $this->actingAs(User::factory()->create())
        ->post("/app-instances/{$instance->id}/backup/enable", ['interval_minutes' => 7])
        ->assertSessionHasErrors('interval_minutes');

    expect(AgentCommand::count())->toBe(0)->and(BackupSetting::count())->toBe(0);
});

test('disabling backup queues backup.disable and switches it off on the server, keeping the epoch', function () {
    [$instance] = $this->enrolledAgent();
    $user = User::factory()->create();
    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/enable", ['interval_minutes' => 30]);
    $epoch = BackupSetting::firstOrFail()->epoch;

    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/disable")->assertRedirect();

    expect(AgentCommand::where('type', 'backup.disable')->count())->toBe(1);
    $setting = BackupSetting::firstOrFail();
    expect($setting->enabled)->toBeFalse()->and($setting->epoch)->toBe($epoch);

    Event::assertDispatched(BackupStatusUpdated::class, fn ($e) => $e->backup['enabled'] === false && $e->backup['health'] === 'grey');
});

test('backup now and apply config queue their commands', function () {
    [$instance] = $this->enrolledAgent();
    $user = User::factory()->create();

    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/now")->assertSessionHas('error');
    expect(AgentCommand::count())->toBe(0);

    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/enable", ['interval_minutes' => 30]);
    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/now")->assertSessionHas('success');
    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/apply-config")->assertSessionHas('success');
    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/apply-config");

    expect(AgentCommand::where('type', 'backup.now')->count())->toBe(1)
        ->and(AgentCommand::where('type', 'backup.apply_config')->count())->toBe(1);
});

test('instances without an agent cannot be given backup commands', function () {
    $instance = \App\Models\AppInstance::factory()->create();

    $this->actingAs(User::factory()->create())
        ->post("/app-instances/{$instance->id}/backup/enable", ['interval_minutes' => 30])
        ->assertSessionHas('error');

    expect(AgentCommand::count())->toBe(0);
});

test('guests cannot touch backup', function () {
    [$instance] = $this->enrolledAgent();

    $this->post("/app-instances/{$instance->id}/backup/enable", ['interval_minutes' => 30])->assertRedirect('/login');
    $this->post("/app-instances/{$instance->id}/backup/disable")->assertRedirect('/login');
});

test('the generic command endpoint does not accept backup types', function () {
    [$instance] = $this->enrolledAgent();

    $this->actingAs(User::factory()->create())
        ->post("/app-instances/{$instance->id}/agent-commands", ['type' => 'backup.enable'])
        ->assertSessionHasErrors('type');
});

test('the heartbeat stores the backup object and broadcasts once it changes', function () {
    [$instance, $agent, $key] = $this->enrolledAgent();
    BackupSetting::create(['app_instance_id' => $instance->id, 'enabled' => true, 'epoch' => 'e1', 'interval_minutes' => 30, 'enabled_at' => now()]);

    $backup = [
        'enabled' => true, 'state' => 'active', 'epoch' => 'e1', 'interval_minutes' => 30,
        'last_confirmed_seq' => 247, 'last_confirmed_at' => '2026-12-18T14:00:06Z',
        'waiting_pieces' => 1, 'oldest_waiting_minutes' => 3,
        'current_upload' => ['seq' => 248, 'percent' => 60, 'kbps' => 120],
        'binlog_file' => 'binlog.000319', 'binlog_disk_mb' => 220, 'last_error' => null,
        'unknown_key' => 'dropped',
    ];

    $this->postJson('/api/agent/v1/heartbeat', heartbeatBody($backup), $this->bearer($key))->assertOk();

    $stored = $agent->fresh()->last_status['backup'];
    expect($stored['state'])->toBe('active')
        ->and($stored['current_upload'])->toBe(['seq' => 248, 'percent' => 60, 'kbps' => 120])
        ->and($stored['binlog_disk_mb'])->toBe(220)
        ->and($stored)->not->toHaveKey('unknown_key');

    Event::assertDispatchedTimes(BackupStatusUpdated::class, 1);
    Event::assertDispatched(BackupStatusUpdated::class, fn ($e) => $e->backup['state'] === 'active'
        && $e->backup['current_upload']['percent'] === 60
        && $e->backup['last_confirmed_seq'] === 247
        && $e->backup['health'] === 'yellow'); // waiting_first_piece: nothing stored on the server yet

    // identical heartbeat: nothing changed, no new event
    $this->postJson('/api/agent/v1/heartbeat', heartbeatBody($backup), $this->bearer($key))->assertOk();
    Event::assertDispatchedTimes(BackupStatusUpdated::class, 1);

    // progress moved: broadcast again
    $backup['current_upload']['percent'] = 80;
    $this->postJson('/api/agent/v1/heartbeat', heartbeatBody($backup), $this->bearer($key))->assertOk();
    Event::assertDispatchedTimes(BackupStatusUpdated::class, 2);
});

test('heartbeats of instances with backup off do not broadcast backup status', function () {
    [, , $key] = $this->enrolledAgent();

    $this->postJson('/api/agent/v1/heartbeat', heartbeatBody(['enabled' => false]), $this->bearer($key))->assertOk();
    $this->postJson('/api/agent/v1/heartbeat', ['state' => 'idle'], $this->bearer($key))->assertOk();

    Event::assertNotDispatched(BackupStatusUpdated::class);
});

test('a green light goes yellow, then red, as time passes without pieces (scheduler refresh)', function () {
    [$instance, , $key] = $this->enrolledAgent(['app_id' => 'nemis']);
    BackupSetting::create(['app_instance_id' => $instance->id, 'enabled' => true, 'epoch' => 'e1', 'interval_minutes' => 30, 'enabled_at' => now()->subDay()]);
    BackupPiece::create([
        'app_instance_id' => $instance->id, 'epoch' => 'e1', 'seq' => 1, 'binlog_file' => 'binlog.000001',
        'sha256' => str_repeat('a', 64), 'chain' => str_repeat('b', 64), 'size' => 10, 'raw_size' => 20,
        'path' => 'x', 'received_at' => now(),
    ]);
    $beat = fn () => $this->postJson('/api/agent/v1/heartbeat', heartbeatBody(['enabled' => true, 'state' => 'active']), $this->bearer($key))->assertOk();

    $beat();
    expect(BackupSetting::firstOrFail()->health)->toBe('green');

    $this->travel(50)->minutes();
    $beat(); // agent alive, last piece 50 minutes old
    expect(BackupSetting::firstOrFail()->health)->toBe('yellow');

    $this->travel(80)->minutes(); // 130 minutes, agent silent for 80
    Event::fake([BackupStatusUpdated::class]);
    expect(app(\App\Services\Backup\BackupStatus::class)->refreshHealth())->toBe(1);
    expect(BackupSetting::firstOrFail()->health)->toBe('red');
    Event::assertDispatched(BackupStatusUpdated::class, fn ($e) => $e->backup['health'] === 'red' && $e->backup['reason'] === 'agent_offline');

    // nothing changed since: no further broadcast
    expect(app(\App\Services\Backup\BackupStatus::class)->refreshHealth())->toBe(0);
});

test('an enabled instance announces its backup status when the agent goes offline', function () {
    [$instance, , $key] = $this->enrolledAgent();
    BackupSetting::create(['app_instance_id' => $instance->id, 'enabled' => true, 'epoch' => 'e1', 'interval_minutes' => 30, 'enabled_at' => now()]);
    $this->postJson('/api/agent/v1/heartbeat', heartbeatBody(['enabled' => true, 'state' => 'active']), $this->bearer($key))->assertOk();
    Event::fake([BackupStatusUpdated::class, AgentStatusUpdated::class]);

    $this->travel(91)->seconds();
    expect(app(AgentPresence::class)->announceOffline())->toBe(1);

    Event::assertDispatched(BackupStatusUpdated::class, fn ($e) => $e->instanceId === $instance->id && $e->backup['agent_online'] === false);
});

test('an instance with backup off announces nothing when its agent goes offline', function () {
    [, , $key] = $this->enrolledAgent();
    $this->postJson('/api/agent/v1/heartbeat', ['state' => 'idle'], $this->bearer($key))->assertOk();
    Event::fake([BackupStatusUpdated::class, AgentStatusUpdated::class]);

    $this->travel(91)->seconds();
    expect(app(AgentPresence::class)->announceOffline())->toBe(1);

    Event::assertNotDispatched(BackupStatusUpdated::class);
});

test('instance pages carry the backup summary, ledger and chart data', function () {
    $this->withoutVite();
    [$instance] = $this->enrolledAgent();
    BackupSetting::create(['app_instance_id' => $instance->id, 'enabled' => true, 'epoch' => 'e1', 'interval_minutes' => 30, 'enabled_at' => now()]);
    foreach ([1, 2] as $seq) {
        BackupPiece::create([
            'app_instance_id' => $instance->id, 'epoch' => 'e1', 'seq' => $seq, 'binlog_file' => "binlog.00000{$seq}",
            'sha256' => str_repeat('a', 64), 'chain' => str_repeat('b', 64), 'size' => 10, 'raw_size' => 20,
            'path' => 'x', 'received_at' => now(),
        ]);
    }
    $user = User::factory()->create();

    $this->actingAs($user)->get('/app-instances')->assertOk()->assertInertia(fn ($page) => $page
        ->component('AppInstances/Index')->where('instances.0.backup.last_seq', 2)->where('instances.0.backup.enabled', true));

    $this->actingAs($user)->get("/app-instances/{$instance->id}")->assertOk()->assertInertia(fn ($page) => $page
        ->component('AppInstances/Show')->where('backup.latest_piece.seq', 2)->has('pieces', 2)->has('chart_pieces', 2)
        ->where('pieces.0.seq', 2)->missing('pieces.0.path'));
});
