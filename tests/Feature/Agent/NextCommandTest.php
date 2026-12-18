<?php

use App\Enums\CommandStatus;
use App\Events\CommandStatusChanged;
use App\Models\AppInstance;
use App\Services\Agent\CommandDispatcher;
use App\Services\Agent\CommandQueue;
use Illuminate\Support\Facades\Event;

function publicKeyOf(string $b64): string
{
    return base64_decode($b64);
}

test('no queued command gives 204', function () {
    [, , $key] = $this->enrolledAgent();

    $this->getJson('/api/agent/v1/commands/next', $this->bearer($key))->assertNoContent();
});

test('a queued command is returned as a signed envelope and marked delivered', function () {
    Event::fake([CommandStatusChanged::class]);
    $instance = AppInstance::factory()->create(['app_id' => 'nemis']);
    $enrolled = $this->postJson('/api/agent/v1/enroll', $this->enrollBody($instance))->assertOk();
    $publicKey = $enrolled->json('command_public_key');
    $key = $enrolled->json('agent_key');

    $command = app(CommandDispatcher::class)->dispatch($instance, 'deploy');

    $response = $this->getJson('/api/agent/v1/commands/next', $this->bearer($key))->assertOk();

    $bytes = base64_decode($response->json('payload'), true);
    $signature = base64_decode($response->json('signature'), true);
    expect(sodium_crypto_sign_verify_detached($signature, $bytes, publicKeyOf($publicKey)))->toBeTrue();

    $payload = json_decode($bytes, true);
    expect($payload)->toMatchArray(['id' => $command->id, 'app_id' => 'nemis', 'type' => 'deploy']);
    expect($bytes)->toContain('"args":{}');
    expect($payload['issued_at'])->toMatch('/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/');
    expect($payload['expires_at'])->toMatch('/Z$/');

    // tampering breaks the signature
    expect(sodium_crypto_sign_verify_detached($signature, $bytes.' ', publicKeyOf($publicKey)))->toBeFalse();

    $command->refresh();
    expect($command->status)->toBe(CommandStatus::Delivered)->and($command->delivered_at)->not->toBeNull();
    Event::assertDispatched(CommandStatusChanged::class, fn ($e) => $e->command['status'] === 'delivered');

    // a delivered command is not handed out again straight away
    $this->getJson('/api/agent/v1/commands/next', $this->bearer($key))->assertNoContent();
});

test('oldest command comes first and other instances are isolated', function () {
    [$instance, , $key] = $this->enrolledAgent();
    [$other] = $this->enrolledAgent();

    $first = app(CommandDispatcher::class)->dispatch($instance, 'ping');
    $this->travel(1)->seconds();
    app(CommandDispatcher::class)->dispatch($instance, 'deploy');
    app(CommandDispatcher::class)->dispatch($other, 'deploy');

    $res = $this->getJson('/api/agent/v1/commands/next', $this->bearer($key))->assertOk();
    expect(json_decode(base64_decode($res->json('payload')), true)['id'])->toBe($first->id);
});

test('a delivered command without accepted goes back to the queue after 60 seconds', function () {
    [$instance, , $key] = $this->enrolledAgent();
    $command = app(CommandDispatcher::class)->dispatch($instance, 'deploy');

    $this->getJson('/api/agent/v1/commands/next', $this->bearer($key))->assertOk();

    $this->travel(30)->seconds();
    $this->getJson('/api/agent/v1/commands/next', $this->bearer($key))->assertNoContent();

    $this->travel(31)->seconds();
    $res = $this->getJson('/api/agent/v1/commands/next', $this->bearer($key))->assertOk();
    expect(json_decode(base64_decode($res->json('payload')), true)['id'])->toBe($command->id);
});

test('commands past expires_at are expired and not delivered', function () {
    Event::fake([CommandStatusChanged::class]);
    [$instance, , $key] = $this->enrolledAgent();
    $command = app(CommandDispatcher::class)->dispatch($instance, 'deploy');

    $this->travel(11)->minutes();

    $this->getJson('/api/agent/v1/commands/next', $this->bearer($key))->assertNoContent();
    expect($command->fresh()->status)->toBe(CommandStatus::Expired);
    Event::assertDispatched(CommandStatusChanged::class, fn ($e) => $e->command['status'] === 'expired');
});

test('the sweep fails running commands that went silent for too long', function () {
    [$instance] = $this->enrolledAgent();
    $command = app(CommandDispatcher::class)->dispatch($instance, 'deploy');
    $command->update(['status' => CommandStatus::Running]);

    $this->travel(46)->minutes();
    app(CommandQueue::class)->failStaleRunning();

    expect($command->fresh()->status)->toBe(CommandStatus::Failed);
});
