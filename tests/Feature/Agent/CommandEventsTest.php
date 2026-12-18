<?php

use App\Enums\CommandStatus;
use App\Events\CommandEventsAppended;
use App\Events\CommandStatusChanged;
use App\Models\AgentCommandEvent;
use App\Services\Agent\CommandDispatcher;
use Illuminate\Support\Facades\Event;

function ev(int $seq, string $type, array $data = [], ?string $at = null): array
{
    return ['seq' => $seq, 'type' => $type, 'at' => $at ?? now()->utc()->format('Y-m-d\TH:i:s\Z'), 'data' => $data];
}

test('accepted moves the command to running and stores events', function () {
    Event::fake([CommandEventsAppended::class, CommandStatusChanged::class]);
    [$instance, , $key] = $this->enrolledAgent();
    $command = app(CommandDispatcher::class)->dispatch($instance, 'deploy');

    $this->postJson("/api/agent/v1/commands/{$command->id}/events", ['events' => [
        ev(1, 'accepted'),
        ev(2, 'step', ['key' => 'pull', 'label' => 'Pulling', 'status' => 'started']),
        ev(3, 'log', ['stream' => 'stdout', 'line' => 'hello']),
    ]], $this->bearer($key))->assertOk()->assertJson(['ok' => true, 'last_seq' => 3]);

    $command->refresh();
    expect($command->status)->toBe(CommandStatus::Running)
        ->and($command->started_at)->not->toBeNull()
        ->and($command->last_seq)->toBe(3);
    expect(AgentCommandEvent::count())->toBe(3);

    Event::assertDispatched(CommandEventsAppended::class, fn ($e) => count($e->events) === 3 && $e->commandId === $command->id);
    Event::assertDispatched(CommandStatusChanged::class, fn ($e) => $e->command['status'] === 'running');
});

test('resending a batch is idempotent', function () {
    Event::fake([CommandEventsAppended::class, CommandStatusChanged::class]);
    [$instance, , $key] = $this->enrolledAgent();
    $command = app(CommandDispatcher::class)->dispatch($instance, 'deploy');
    $body = ['events' => [ev(1, 'accepted'), ev(2, 'log', ['stream' => 'stdout', 'line' => 'a'])]];

    $this->postJson("/api/agent/v1/commands/{$command->id}/events", $body, $this->bearer($key))->assertOk();
    $this->postJson("/api/agent/v1/commands/{$command->id}/events", $body, $this->bearer($key))
        ->assertOk()->assertJson(['last_seq' => 2]);

    // overlapping batch only stores the new one
    $this->postJson("/api/agent/v1/commands/{$command->id}/events", ['events' => [ev(2, 'log'), ev(3, 'log', ['line' => 'b'])]], $this->bearer($key))
        ->assertOk()->assertJson(['last_seq' => 3]);

    expect(AgentCommandEvent::count())->toBe(3);
    Event::assertDispatchedTimes(CommandEventsAppended::class, 2);
});

test('finished succeeded stores result and updates last_deploy_at', function () {
    Event::fake([CommandEventsAppended::class, CommandStatusChanged::class]);
    [$instance, , $key] = $this->enrolledAgent();
    expect($instance->last_deploy_at)->toBeNull();
    $command = app(CommandDispatcher::class)->dispatch($instance, 'deploy');

    $this->postJson("/api/agent/v1/commands/{$command->id}/events", ['events' => [
        ev(1, 'accepted'),
        ev(2, 'finished', ['status' => 'succeeded', 'exit_code' => 0, 'duration_ms' => 245000, 'message' => '', 'pos_version_before' => '9a8be4be', 'pos_version_after' => 'c3b31f5']),
    ]], $this->bearer($key))->assertOk()->assertJson(['last_seq' => 2]);

    $command->refresh();
    expect($command->status)->toBe(CommandStatus::Succeeded)
        ->and($command->exit_code)->toBe(0)
        ->and($command->pos_version_before)->toBe('9a8be4be')
        ->and($command->pos_version_after)->toBe('c3b31f5')
        ->and($command->finished_at)->not->toBeNull()
        ->and($command->message)->toBeNull();
    expect($instance->fresh()->last_deploy_at)->not->toBeNull();
});

test('failed and rejected finishes do not touch last_deploy_at', function () {
    Event::fake([CommandEventsAppended::class, CommandStatusChanged::class]);
    [$instance, , $key] = $this->enrolledAgent();

    $failed = app(CommandDispatcher::class)->dispatch($instance, 'deploy');
    $this->postJson("/api/agent/v1/commands/{$failed->id}/events", ['events' => [
        ev(1, 'accepted'),
        ev(2, 'finished', ['status' => 'failed', 'exit_code' => 1, 'message' => 'deploy.sh exited 1']),
    ]], $this->bearer($key))->assertOk();

    $rejected = app(CommandDispatcher::class)->dispatch($instance, 'deploy');
    $this->postJson("/api/agent/v1/commands/{$rejected->id}/events", ['events' => [
        ev(1, 'finished', ['status' => 'rejected', 'message' => 'bad signature']),
    ]], $this->bearer($key))->assertOk();

    expect($failed->fresh()->status)->toBe(CommandStatus::Failed)->and($failed->fresh()->message)->toBe('deploy.sh exited 1');
    expect($rejected->fresh()->status)->toBe(CommandStatus::Rejected);
    expect($instance->fresh()->last_deploy_at)->toBeNull();
});

test('a command of another instance is a 404', function () {
    [, , $key] = $this->enrolledAgent();
    [$otherInstance] = $this->enrolledAgent();
    $foreign = app(CommandDispatcher::class)->dispatch($otherInstance, 'deploy');

    $this->postJson("/api/agent/v1/commands/{$foreign->id}/events", ['events' => [ev(1, 'accepted')]], $this->bearer($key))
        ->assertNotFound();
    $this->postJson('/api/agent/v1/commands/does-not-exist/events', ['events' => [ev(1, 'accepted')]], $this->bearer($key))
        ->assertNotFound();

    expect(AgentCommandEvent::count())->toBe(0);
});

test('event validation', function () {
    [$instance, , $key] = $this->enrolledAgent();
    $command = app(CommandDispatcher::class)->dispatch($instance, 'deploy');

    $this->postJson("/api/agent/v1/commands/{$command->id}/events", ['events' => [['seq' => 0, 'type' => 'nope', 'at' => 'x']]], $this->bearer($key))
        ->assertUnprocessable();
});

test('large batches are broadcast in chunks below the websocket message limit', function () {
    Event::fake([CommandEventsAppended::class, CommandStatusChanged::class]);
    [$instance, , $key] = $this->enrolledAgent();
    $command = app(CommandDispatcher::class)->dispatch($instance, 'deploy');

    $events = [];
    for ($i = 1; $i <= 60; $i++) {
        $events[] = ev($i, 'log', ['stream' => 'stdout', 'line' => str_repeat('x', 1000)]);
    }

    $this->postJson("/api/agent/v1/commands/{$command->id}/events", ['events' => $events], $this->bearer($key))->assertOk();

    expect(AgentCommandEvent::count())->toBe(60);
    Event::assertDispatched(CommandEventsAppended::class, fn ($e) => strlen(json_encode($e->broadcastWith())) < 8000);
    Event::assertNotDispatched(CommandEventsAppended::class, fn ($e) => strlen(json_encode($e->broadcastWith())) >= 8000);
});
