<?php

use App\Models\AppInstance;
use App\Models\User;
use Illuminate\Support\Facades\Http;

test('check-all asks every active shop and records who answered', function () {
    $up = AppInstance::factory()->create(['external_url' => 'https://up.test', 'internal_url' => null, 'status' => 'error', 'last_ping_at' => null]);
    $down = AppInstance::factory()->create(['external_url' => 'https://down.test', 'internal_url' => null, 'last_ping_at' => null]);
    $inactive = AppInstance::factory()->create(['external_url' => 'https://off.test', 'internal_url' => null, 'is_active' => false]);

    Http::fake([
        'up.test/*' => Http::response(['status' => 'running']),
        'down.test/*' => Http::response([], 500),
        '*' => Http::response([], 404),
    ]);

    $response = $this->actingAs(User::factory()->create())
        ->postJson(route('app-instances.check-all'))
        ->assertOk();

    expect($up->fresh()->status)->toBe('running')
        ->and($up->fresh()->last_ping_at)->not->toBeNull()
        ->and($down->fresh()->last_ping_at)->toBeNull();

    $rows = collect($response->json('instances'))->keyBy('id');
    expect($rows[$up->id]['is_online'])->toBeTrue()
        ->and($rows[$down->id]['is_online'])->toBeFalse();

    Http::assertNotSent(fn ($request) => str_contains($request->url(), 'off.test'));
});

test('check-all needs a signed-in user', function () {
    $this->postJson(route('app-instances.check-all'))->assertUnauthorized();
});
