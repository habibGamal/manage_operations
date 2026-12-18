<?php

use App\Models\Agent;
use App\Models\AppInstance;

test('enrollment with a good signature returns a key and stores only its hash', function () {
    $instance = AppInstance::factory()->create(['app_id' => 'nemis']);

    $response = $this->postJson('/api/agent/v1/enroll', $this->enrollBody($instance))
        ->assertOk()
        ->assertJsonPath('instance.app_id', 'nemis')
        ->assertJsonPath('heartbeat_seconds', 60)
        ->assertJsonPath('busy_heartbeat_seconds', 5)
        ->assertJsonPath('poll_seconds', 2);

    $key = $response->json('agent_key');
    expect(strlen($key))->toBeGreaterThanOrEqual(64);
    expect(strlen(base64_decode($response->json('command_public_key'), true)))->toBe(SODIUM_CRYPTO_SIGN_PUBLICKEYBYTES);

    $agent = Agent::firstWhere('app_instance_id', $instance->id);
    expect($agent->key_hash)->toBe(hash('sha256', $key))->and($agent->hostname)->toBe('turbo-pos');
});

test('re-enrolling replaces the key', function () {
    $instance = AppInstance::factory()->create();

    $first = $this->postJson('/api/agent/v1/enroll', $this->enrollBody($instance))->json('agent_key');
    $second = $this->postJson('/api/agent/v1/enroll', $this->enrollBody($instance))->json('agent_key');

    expect($first)->not->toBe($second);
    expect(Agent::count())->toBe(1);
    $this->getJson('/api/agent/v1/commands/next', $this->bearer($first))->assertUnauthorized();
    $this->getJson('/api/agent/v1/commands/next', $this->bearer($second))->assertNoContent();
});

test('a bad signature is rejected', function () {
    $instance = AppInstance::factory()->create();

    $this->postJson('/api/agent/v1/enroll', $this->enrollBody($instance, secret: 'wrong-secret'))
        ->assertUnauthorized()
        ->assertJson(['error' => 'invalid_signature']);

    expect(Agent::count())->toBe(0);
});

test('a stale timestamp is rejected', function () {
    $instance = AppInstance::factory()->create();

    $this->postJson('/api/agent/v1/enroll', $this->enrollBody($instance, now()->subSeconds(301)->timestamp))
        ->assertUnauthorized()
        ->assertJson(['error' => 'invalid_signature']);

    $this->postJson('/api/agent/v1/enroll', $this->enrollBody($instance, now()->addSeconds(301)->timestamp))
        ->assertUnauthorized();

    $this->postJson('/api/agent/v1/enroll', $this->enrollBody($instance, now()->subSeconds(290)->timestamp))
        ->assertOk();
});

test('a nonce cannot be replayed', function () {
    $instance = AppInstance::factory()->create();
    $body = $this->enrollBody($instance, nonce: 'abcdef0123456789');

    $this->postJson('/api/agent/v1/enroll', $body)->assertOk();
    $this->postJson('/api/agent/v1/enroll', $body)->assertUnauthorized()->assertJson(['error' => 'invalid_signature']);
});

test('an unknown or inactive app id gives 404', function () {
    $instance = AppInstance::factory()->make(['app_id' => 'ghost']);
    $this->postJson('/api/agent/v1/enroll', $this->enrollBody($instance))->assertNotFound()->assertJson(['error' => 'unknown_instance']);

    $inactive = AppInstance::factory()->create(['is_active' => false]);
    $this->postJson('/api/agent/v1/enroll', $this->enrollBody($inactive))->assertNotFound();
});

test('enrollment validates the body', function () {
    $this->postJson('/api/agent/v1/enroll', ['app_id' => 'x'])->assertUnprocessable();
});

test('validation errors are JSON even without an Accept header', function () {
    $this->call('POST', '/api/agent/v1/enroll', [], [], [], ['CONTENT_TYPE' => 'application/json'], '{}')
        ->assertUnprocessable();
});

test('bearer auth guards every other agent endpoint', function () {
    $this->postJson('/api/agent/v1/heartbeat', ['state' => 'idle'])->assertUnauthorized();
    $this->getJson('/api/agent/v1/commands/next')->assertUnauthorized();
    $this->postJson('/api/agent/v1/commands/x/events', ['events' => []])->assertUnauthorized();
    $this->getJson('/api/agent/v1/commands/next', ['Authorization' => 'Bearer nope'])->assertUnauthorized();
});
