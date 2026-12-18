<?php

use App\Events\AgentStatusUpdated;
use App\Services\Agent\AgentPresence;
use Illuminate\Support\Facades\Event;

test('heartbeat stores the payload and broadcasts', function () {
    Event::fake([AgentStatusUpdated::class]);
    [$instance, $agent, $key] = $this->enrolledAgent();

    $this->postJson('/api/agent/v1/heartbeat', [
        'agent_version' => '0.2.0',
        'state' => 'idle',
        'current_command_id' => null,
        'pos_version' => '9a8be4be',
        'disk_free_mb' => 64512,
        'mariadb' => 'up',
        'uptime_seconds' => 1388520,
        'backup' => ['enabled' => false],
    ], $this->bearer($key))
        ->assertOk()
        ->assertJson(['ok' => true])
        ->assertJsonStructure(['server_time']);

    $agent->refresh();
    expect($agent->agent_version)->toBe('0.2.0')
        ->and($agent->last_status['pos_version'])->toBe('9a8be4be')
        ->and($agent->isOnline())->toBeTrue();
    expect($instance->fresh()->last_ping_at)->not->toBeNull();

    Event::assertDispatched(AgentStatusUpdated::class, fn ($e) => $e->agent['online'] === true && $e->agent['disk_free_mb'] === 64512);
});

test('heartbeat validates state', function () {
    [, , $key] = $this->enrolledAgent();

    $this->postJson('/api/agent/v1/heartbeat', ['state' => 'sleeping'], $this->bearer($key))->assertUnprocessable();
});

test('agents silent for 90 seconds are announced offline once', function () {
    Event::fake([AgentStatusUpdated::class]);
    [, $agent, $key] = $this->enrolledAgent();
    $this->postJson('/api/agent/v1/heartbeat', ['state' => 'idle'], $this->bearer($key))->assertOk();

    $this->travel(60)->seconds();
    expect(app(AgentPresence::class)->announceOffline())->toBe(0);

    $this->travel(31)->seconds();
    expect($agent->fresh()->isOnline())->toBeFalse();
    expect(app(AgentPresence::class)->announceOffline())->toBe(1);
    expect(app(AgentPresence::class)->announceOffline())->toBe(0);

    Event::assertDispatched(AgentStatusUpdated::class, fn ($e) => $e->agent['online'] === false);
});
