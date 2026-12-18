<?php

use App\Enums\CommandStatus;
use App\Events\CommandStatusChanged;
use App\Models\AgentCommand;
use App\Models\AppInstance;
use App\Models\User;
use Illuminate\Support\Facades\Broadcast;
use Illuminate\Support\Facades\Event;

test('guests cannot queue commands', function () {
    $instance = AppInstance::factory()->create();

    $this->post("/app-instances/{$instance->id}/agent-commands", ['type' => 'deploy'])->assertRedirect('/login');
    $this->getJson('/api/agent/v1/commands/next')->assertUnauthorized();
});

test('the update button creates a deploy command and opens its page', function () {
    Event::fake([CommandStatusChanged::class]);
    [$instance] = $this->enrolledAgent();
    $user = User::factory()->create();

    $response = $this->actingAs($user)->post("/app-instances/{$instance->id}/agent-commands", ['type' => 'deploy']);

    $command = AgentCommand::firstOrFail();
    $response->assertRedirect(route('app-instances.commands.show', [$instance, $command]));
    expect($command->type)->toBe('deploy')
        ->and($command->status)->toBe(CommandStatus::Queued)
        ->and($command->issued_by)->toBe($user->id)
        ->and($command->expires_at->isFuture())->toBeTrue();
    Event::assertDispatched(CommandStatusChanged::class);
});

test('a second click reuses the unfinished deploy', function () {
    [$instance] = $this->enrolledAgent();
    $user = User::factory()->create();

    $this->actingAs($user)->post("/app-instances/{$instance->id}/agent-commands", ['type' => 'deploy']);
    $this->actingAs($user)->post("/app-instances/{$instance->id}/agent-commands", ['type' => 'deploy']);

    expect(AgentCommand::count())->toBe(1);
});

test('instances without an agent cannot receive agent commands', function () {
    $instance = AppInstance::factory()->create();

    $this->actingAs(User::factory()->create())
        ->from('/app-instances')
        ->post("/app-instances/{$instance->id}/agent-commands", ['type' => 'deploy'])
        ->assertRedirect('/app-instances')
        ->assertSessionHas('error');

    expect(AgentCommand::count())->toBe(0);
});

test('bulk deploy queues one command per instance with an agent', function () {
    [$a] = $this->enrolledAgent();
    [$b] = $this->enrolledAgent();
    $noAgent = AppInstance::factory()->create();

    $response = $this->actingAs(User::factory()->create())
        ->post('/agent-commands/bulk-deploy', ['ids' => [$a->id, $b->id, $noAgent->id]]);

    expect(AgentCommand::count())->toBe(2);
    $ids = AgentCommand::pluck('id')->all();
    $response->assertRedirect();
    expect(urldecode($response->headers->get('Location')))->toContain('/agent-commands/bulk');
    foreach ($ids as $id) {
        expect(urldecode($response->headers->get('Location')))->toContain($id);
    }
});

test('pages render with agent data', function () {
    $this->withoutVite();
    [$instance] = $this->enrolledAgent();
    $user = User::factory()->create();
    $command = AgentCommand::create([
        'app_instance_id' => $instance->id, 'type' => 'deploy', 'status' => 'queued',
        'issued_at' => now(), 'expires_at' => now()->addMinutes(10),
    ]);
    $command->events()->create(['seq' => 1, 'type' => 'accepted', 'data' => [], 'at' => now()]);

    $this->actingAs($user)->get('/app-instances')
        ->assertOk()->assertInertia(fn ($page) => $page->component('AppInstances/Index')->where('instances.0.agent.online', false));

    $this->actingAs($user)->get("/app-instances/{$instance->id}")
        ->assertOk()->assertInertia(fn ($page) => $page->component('AppInstances/Show')->has('commands', 1));

    $this->actingAs($user)->get("/app-instances/{$instance->id}/commands/{$command->id}")
        ->assertOk()->assertInertia(fn ($page) => $page->component('Commands/Show')->has('events', 1));

    $this->actingAs($user)->getJson("/app-instances/{$instance->id}/commands/{$command->id}/events?after=0")
        ->assertOk()->assertJsonCount(1, 'events');

    $this->actingAs($user)->get('/agent-commands/bulk?ids[]='.$command->id)
        ->assertOk()->assertInertia(fn ($page) => $page->component('Commands/Bulk')->has('rows', 1));
});

test('a command page of another instance is 404', function () {
    [$instance] = $this->enrolledAgent();
    [$other] = $this->enrolledAgent();
    $command = AgentCommand::create([
        'app_instance_id' => $other->id, 'type' => 'deploy', 'status' => 'queued',
        'issued_at' => now(), 'expires_at' => now()->addMinutes(10),
    ]);

    $this->actingAs(User::factory()->create())
        ->get("/app-instances/{$instance->id}/commands/{$command->id}")->assertNotFound();
});

test('broadcast channels admit signed in users only', function () {
    config([
        'broadcasting.default' => 'reverb',
        'broadcasting.connections.reverb.key' => 'test-key',
        'broadcasting.connections.reverb.secret' => 'test-secret',
        'broadcasting.connections.reverb.app_id' => 'test-app',
    ]);
    Broadcast::forgetDrivers();
    require base_path('routes/channels.php');

    $body = ['socket_id' => '1234.5678', 'channel_name' => 'private-operations'];

    $this->post('/broadcasting/auth', $body)->assertForbidden();

    $this->actingAs(User::factory()->create())->post('/broadcasting/auth', $body)->assertOk()->assertJsonStructure(['auth']);
    $this->actingAs(User::factory()->create())
        ->post('/broadcasting/auth', ['socket_id' => '1234.5678', 'channel_name' => 'private-instances.5'])
        ->assertOk();
});

test('agent:keys refuses to overwrite without --force', function () {
    $before = file_get_contents($this->keyPath);

    $this->artisan('agent:keys')->assertFailed();
    expect(file_get_contents($this->keyPath))->toBe($before);

    $this->artisan('agent:keys --force')->assertSuccessful();
    expect(file_get_contents($this->keyPath))->not->toBe($before);
    expect(strlen(base64_decode(file_get_contents($this->keyPath), true)))->toBe(SODIUM_CRYPTO_SIGN_SECRETKEYBYTES);
});
