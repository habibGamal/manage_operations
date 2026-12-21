<?php

use App\Events\BackupStatusUpdated;
use App\Jobs\ShadowRebuild;
use App\Models\AgentCommand;
use App\Models\BackupFull;
use App\Models\BackupSetting;
use App\Models\User;
use Illuminate\Support\Facades\Bus;
use Illuminate\Support\Facades\Event;

beforeEach(function () {
    $this->backupRoot = sys_get_temp_dir().'/backup-full-test-'.uniqid();
    config(['agent.backup_root' => $this->backupRoot]);
    Event::fake([BackupStatusUpdated::class]);
});

afterEach(function () {
    if (is_dir($this->backupRoot)) {
        exec('rm -rf '.escapeshellarg($this->backupRoot));
    }
});

/** @return array{0: \App\Models\AppInstance, 1: \App\Models\Agent, 2: string} */
function fullAgent(): array
{
    [$instance, $agent, $key] = test()->enrolledAgent(['app_id' => 'nemis']);
    BackupSetting::create([
        'app_instance_id' => $instance->id, 'enabled' => true, 'interval_minutes' => 30,
        'epoch' => 'epoch-1', 'enabled_at' => now(),
    ]);

    return [$instance, $agent, $key];
}

/** Three chunks of 10, 10 and 4 bytes. */
function fullChunks(): array
{
    return ['0123456789', 'abcdefghij', 'XYZ!'];
}

/** @return array<string, mixed> */
function fullBody(array $override = [], ?array $chunks = null): array
{
    $chunks ??= fullChunks();
    $whole = implode('', $chunks);

    return array_merge([
        'epoch' => 'epoch-1', 'kind' => 'db', 'size' => strlen($whole), 'sha256' => hash('sha256', $whole),
        'chunk_size' => 10, 'chunks' => count($chunks), 'raw_size' => 999,
        'binlog_file' => 'binlog.000321', 'binlog_pos' => 389, 'gtid_pos' => '[0-1-88301]',
        'made_at' => '2026-12-18T01:00:03Z',
    ], $override);
}

function fullCreate(string $key, array $body = []): \Illuminate\Testing\TestResponse
{
    return test()->postJson('/api/agent/v1/backup/fulls', fullBody($body), test()->bearer($key));
}

function fullPutChunk(string $key, string $id, int $n, string $body, ?string $sha = null): \Illuminate\Testing\TestResponse
{
    $server = test()->transformHeadersToServerVars([
        'Authorization' => 'Bearer '.$key,
        'Content-Type' => 'application/octet-stream',
        'X-Chunk-Sha256' => $sha ?? hash('sha256', $body),
    ]);

    $server['CONTENT_LENGTH'] = strlen($body); // a real request always has it; Laravel's size check reads it

    return test()->call('PUT', "/api/agent/v1/backup/fulls/{$id}/chunks/{$n}", [], [], [], $server, $body);
}

test('full copy endpoints need the agent key', function () {
    $this->postJson('/api/agent/v1/backup/fulls', [])->assertUnauthorized();
    $this->call('PUT', '/api/agent/v1/backup/fulls/x/chunks/0', [], [], [], [], 'x')->assertUnauthorized();
    $this->postJson('/api/agent/v1/backup/fulls/x/complete')->assertUnauthorized();
    $this->getJson('/api/agent/v1/backup/fulls/x')->assertUnauthorized();
    $this->getJson('/api/agent/v1/backup/restores/x/download')->assertUnauthorized();
});

test('creating a full copy answers 201, the same copy again answers 200 with what was received', function () {
    [, , $key] = fullAgent();

    $created = fullCreate($key)->assertCreated()->assertJson(['status' => 'uploading', 'received_chunks' => []]);
    $id = $created->json('id');
    expect($id)->toBeString();

    fullPutChunk($key, $id, 1, fullChunks()[1])->assertOk();

    fullCreate($key)->assertOk()->assertExactJson(['id' => $id, 'status' => 'uploading', 'received_chunks' => [1]]);
    expect(BackupFull::count())->toBe(1);

    $row = BackupFull::firstOrFail();
    expect($row->kind)->toBe('db')->and($row->binlog_file)->toBe('binlog.000321')->and($row->binlog_pos)->toBe(389)
        ->and($row->gtid_pos)->toBe('[0-1-88301]')->and($row->raw_size)->toBe(999)
        ->and($row->made_at->toIso8601String())->toBe('2026-12-18T01:00:03+00:00');
});

test('a copy for another epoch, or when backup was never enabled, is a wrong_epoch', function () {
    [, , $key] = fullAgent();

    fullCreate($key, ['epoch' => 'old'])->assertStatus(409)->assertExactJson(['error' => 'wrong_epoch', 'epoch' => 'epoch-1']);
    expect(BackupFull::count())->toBe(0);

    [, , $other] = test()->enrolledAgent(['app_id' => 'other']);
    fullCreate($other)->assertStatus(409)->assertJson(['error' => 'wrong_epoch', 'epoch' => null]);
});

test('invalid create bodies are refused', function () {
    [, , $key] = fullAgent();

    fullCreate($key, ['kind' => 'zip'])->assertStatus(422)->assertJson(['error' => 'invalid_request']);
    fullCreate($key, ['sha256' => 'abc'])->assertStatus(422);
    fullCreate($key, ['chunks' => 5])->assertStatus(422); // 24 bytes in chunks of 10 are 3 chunks
    fullCreate($key, ['binlog_file' => '../etc/passwd'])->assertStatus(422);
    fullCreate($key, ['made_at' => 'yesterday-ish'])->assertStatus(422);
    fullCreate($key, ['chunk_size' => 100 * 1048576, 'chunks' => 1])->assertStatus(422);
    expect(BackupFull::count())->toBe(0);

    config(['agent.backup_max_full_mb' => 0]); // max(1, 0) MB
    fullCreate($key, ['size' => 2 * 1048576, 'chunk_size' => 1048576, 'chunks' => 2])->assertStatus(413);
});

test('chunks are stored once, repeats are already_stored and a different body for the same chunk conflicts', function () {
    [$instance, , $key] = fullAgent();
    $id = fullCreate($key)->json('id');
    $chunks = fullChunks();

    fullPutChunk($key, $id, 0, $chunks[0])->assertOk()->assertExactJson(['n' => 0, 'status' => 'stored']);
    fullPutChunk($key, $id, 0, $chunks[0])->assertOk()->assertExactJson(['n' => 0, 'status' => 'already_stored']);
    fullPutChunk($key, $id, 0, 'ZZZZZZZZZZ')->assertStatus(409)->assertExactJson(['error' => 'chunk_conflict']);
    fullPutChunk($key, $id, 2, $chunks[2])->assertOk()->assertJson(['status' => 'stored']);

    $file = $this->backupRoot.'/nemis/epoch-1/fulls/'.$id.'/chunks/000000';
    expect(file_get_contents($file))->toBe($chunks[0])
        ->and(BackupFull::firstOrFail()->chunks_received)->toBe(2);

    $this->getJson("/api/agent/v1/backup/fulls/{$id}", $this->bearer($key))
        ->assertOk()->assertExactJson(['id' => $id, 'kind' => 'db', 'status' => 'uploading', 'received_chunks' => [0, 2]]);

    Event::assertDispatched(BackupStatusUpdated::class, fn ($e) => collect($e->backup['fulls'])->contains(fn ($f) => $f['id'] === $id && $f['chunks_received'] === 2));
});

test('chunk errors: sha_mismatch, bad_chunk_size, unknown copy and chunk number', function () {
    [, , $key] = fullAgent();
    $id = fullCreate($key)->json('id');
    $chunks = fullChunks();

    fullPutChunk($key, $id, 0, $chunks[0], str_repeat('0', 64))->assertStatus(422)->assertExactJson(['error' => 'sha_mismatch']);
    fullPutChunk($key, $id, 0, 'short')->assertStatus(422)->assertJson(['error' => 'bad_chunk_size', 'expected_bytes' => 10]);
    fullPutChunk($key, $id, 1, 'this body is far too long')->assertStatus(422)->assertJson(['error' => 'bad_chunk_size']);
    fullPutChunk($key, $id, 2, $chunks[0])->assertStatus(422)->assertJson(['error' => 'bad_chunk_size', 'expected_bytes' => 4]); // last chunk is 4 bytes
    fullPutChunk($key, $id, 3, $chunks[0])->assertStatus(422)->assertJson(['error' => 'bad_chunk_index']);
    fullPutChunk($key, '00000000-0000-0000-0000-000000000000', 0, $chunks[0])->assertNotFound();

    expect(BackupFull::firstOrFail()->chunks_received)->toBe(0);
});

test('another instance cannot see or feed a copy', function () {
    [, , $key] = fullAgent();
    $id = fullCreate($key)->json('id');
    [, , $other] = test()->enrolledAgent(['app_id' => 'other']);

    fullPutChunk($other, $id, 0, fullChunks()[0])->assertNotFound();
    $this->postJson("/api/agent/v1/backup/fulls/{$id}/complete", [], $this->bearer($other))->assertNotFound();
    $this->getJson("/api/agent/v1/backup/fulls/{$id}", $this->bearer($other))->assertNotFound();
});

test('complete reports missing chunks, then joins the file, deletes the chunk folder and is repeatable', function () {
    [, , $key] = fullAgent();
    $id = fullCreate($key)->json('id');
    $chunks = fullChunks();
    fullPutChunk($key, $id, 0, $chunks[0])->assertOk();
    fullPutChunk($key, $id, 2, $chunks[2])->assertOk();

    $this->postJson("/api/agent/v1/backup/fulls/{$id}/complete", [], $this->bearer($key))
        ->assertStatus(409)->assertExactJson(['error' => 'missing_chunks', 'missing' => [1]]);

    fullPutChunk($key, $id, 1, $chunks[1])->assertOk();

    $done = $this->postJson("/api/agent/v1/backup/fulls/{$id}/complete", [], $this->bearer($key))->assertOk();
    $done->assertJson(['id' => $id, 'status' => 'complete', 'sha256' => hash('sha256', implode('', $chunks))]);
    expect($done->json('received_at'))->toMatch('/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/');

    $joined = $this->backupRoot.'/nemis/epoch-1/fulls/20261218-010003-db-'.$id.'.sql.gz';
    expect(file_get_contents($joined))->toBe(implode('', $chunks))
        ->and(is_dir($this->backupRoot.'/nemis/epoch-1/fulls/'.$id.'/chunks'))->toBeFalse();

    $full = BackupFull::firstOrFail();
    expect($full->status)->toBe('complete')->and($full->received_at)->not->toBeNull()->and($full->path)->toBe('nemis/epoch-1/fulls/20261218-010003-db-'.$id.'.sql.gz');

    // repeated complete, repeated create and repeated chunk are all harmless
    $this->postJson("/api/agent/v1/backup/fulls/{$id}/complete", [], $this->bearer($key))->assertOk()->assertJson(['status' => 'complete']);
    fullCreate($key)->assertOk()->assertJson(['id' => $id, 'status' => 'complete', 'received_chunks' => [0, 1, 2]]);
    fullPutChunk($key, $id, 1, $chunks[1])->assertOk()->assertJson(['status' => 'already_stored']);
    $this->getJson("/api/agent/v1/backup/fulls/{$id}", $this->bearer($key))->assertOk()->assertJson(['status' => 'complete']);

    Event::assertDispatched(BackupStatusUpdated::class, fn ($e) => collect($e->backup['fulls'])->contains(fn ($f) => $f['id'] === $id && $f['status'] === 'complete'));
});

test('a files copy is stored as tar.gz', function () {
    [, , $key] = fullAgent();
    $id = fullCreate($key, ['kind' => 'files', 'binlog_file' => '', 'binlog_pos' => 0, 'gtid_pos' => ''])->assertCreated()->json('id');
    foreach (fullChunks() as $n => $chunk) {
        fullPutChunk($key, $id, $n, $chunk)->assertOk();
    }
    $this->postJson("/api/agent/v1/backup/fulls/{$id}/complete", [], $this->bearer($key))->assertOk();

    expect(is_file($this->backupRoot.'/nemis/epoch-1/fulls/20261218-010003-files-'.$id.'.tar.gz'))->toBeTrue();
});

test('a whole-file sha mismatch fails the copy, and a new copy with the same sha starts clean', function () {
    [, , $key] = fullAgent();
    // The announced sha does not match the bytes that arrive.
    $id = fullCreate($key, ['sha256' => str_repeat('a', 64)])->json('id');
    foreach (fullChunks() as $n => $chunk) {
        fullPutChunk($key, $id, $n, $chunk)->assertOk();
    }

    $this->postJson("/api/agent/v1/backup/fulls/{$id}/complete", [], $this->bearer($key))
        ->assertStatus(422)->assertExactJson(['error' => 'sha_mismatch']);

    $full = BackupFull::firstOrFail();
    expect($full->status)->toBe('failed')->and($full->path)->toBeNull()
        ->and(is_dir($this->backupRoot.'/nemis/epoch-1/fulls/'.$id.'/chunks'))->toBeFalse();

    $this->postJson("/api/agent/v1/backup/fulls/{$id}/complete", [], $this->bearer($key))->assertStatus(409)->assertJson(['error' => 'copy_failed']);
    fullPutChunk($key, $id, 0, fullChunks()[0])->assertStatus(409)->assertJson(['error' => 'copy_failed']);

    $again = fullCreate($key, ['sha256' => str_repeat('a', 64)])->assertCreated();
    expect($again->json('id'))->not->toBe($id)->and(BackupFull::count())->toBe(1);
});

test('completing a db copy queues a shadow rebuild only when the shadow feature is on', function () {
    Bus::fake([ShadowRebuild::class]);
    [, , $key] = fullAgent();

    $finish = function (array $override) use ($key) {
        $id = fullCreate($key, $override)->json('id');
        foreach (fullChunks() as $n => $chunk) {
            fullPutChunk($key, $id, $n, $chunk)->assertOk();
        }
        $this->postJson("/api/agent/v1/backup/fulls/{$id}/complete", [], $this->bearer($key))->assertOk();
    };

    $finish([]);
    Bus::assertNotDispatched(ShadowRebuild::class);

    config(['agent.shadow.username' => 'shadow']);
    $finish(['kind' => 'files', 'sha256' => hash('sha256', implode('', fullChunks()))]);
    Bus::assertNotDispatched(ShadowRebuild::class);

    $finish(['made_at' => '2026-12-19T01:00:03Z', 'binlog_file' => 'binlog.000400']);
    Bus::assertDispatchedTimes(ShadowRebuild::class, 0); // same bytes = same (epoch, kind, sha256): the first db copy is reused

    $other = ['chunks' => [str_repeat('q', 10), 'r']];
    $id = $this->postJson('/api/agent/v1/backup/fulls', fullBody([], $other['chunks']) + [], $this->bearer($key))->json('id');
    fullPutChunk($key, $id, 0, $other['chunks'][0])->assertOk();
    fullPutChunk($key, $id, 1, $other['chunks'][1])->assertOk();
    $this->postJson("/api/agent/v1/backup/fulls/{$id}/complete", [], $this->bearer($key))->assertOk();
    Bus::assertDispatched(ShadowRebuild::class, fn ($job) => $job->queue === 'backup');
});

test('raw bodies of 8 MiB and more pass PHP post_max_size (default 8M) on the agent routes', function () {
    [, , $key] = fullAgent();
    $size = 9 * 1048576;
    $body = str_repeat('x', $size);

    $id = fullCreate($key, [
        'size' => $size, 'sha256' => hash('sha256', $body), 'chunk_size' => $size, 'chunks' => 1,
    ])->assertCreated()->json('id');

    fullPutChunk($key, $id, 0, $body)->assertOk()->assertJson(['status' => 'stored']);
    $this->postJson("/api/agent/v1/backup/fulls/{$id}/complete", [], $this->bearer($key))->assertOk();

    expect(filesize($this->backupRoot.'/nemis/epoch-1/fulls/20261218-010003-db-'.$id.'.sql.gz'))->toBe($size);
});

test('the heartbeat stores the full copy fields of protocol 8.5', function () {
    [$instance, $agent, $key] = fullAgent();

    $backup = [
        'enabled' => true, 'state' => 'active', 'epoch' => 'epoch-1', 'interval_minutes' => 30,
        'db_name' => 'turbo_db',
        'last_full' => ['kind' => 'db', 'id' => 'abc', 'made_at' => '2026-12-18T01:00:03Z', 'size' => 83886080],
        'next_full_at' => '2026-12-25T01:00:00Z',
        'full_upload' => ['kind' => 'db', 'id' => 'abc', 'chunk' => 4, 'chunks' => 10, 'percent' => 40, 'kbps' => 300, 'junk' => 1],
    ];

    $this->postJson('/api/agent/v1/heartbeat', ['state' => 'busy', 'backup' => $backup], $this->bearer($key))->assertOk();

    $stored = $agent->fresh()->last_status['backup'];
    expect($stored['db_name'])->toBe('turbo_db')
        ->and($stored['last_full'])->toBe(['kind' => 'db', 'id' => 'abc', 'made_at' => '2026-12-18T01:00:03Z', 'size' => 83886080])
        ->and($stored['next_full_at'])->toBe('2026-12-25T01:00:00Z')
        ->and($stored['full_upload'])->toBe(['kind' => 'db', 'id' => 'abc', 'chunk' => 4, 'chunks' => 10, 'percent' => 40, 'kbps' => 300]);

    Event::assertDispatched(BackupStatusUpdated::class, fn ($e) => $e->backup['full_upload']['percent'] === 40
        && $e->backup['next_full_at'] === '2026-12-25T01:00:00Z' && $e->backup['last_full']['size'] === 83886080 && $e->backup['db_name'] === 'turbo_db');

    // upload finished: null clears it
    unset($backup['full_upload']);
    $this->postJson('/api/agent/v1/heartbeat', ['state' => 'idle', 'backup' => $backup], $this->bearer($key))->assertOk();
    expect($agent->fresh()->last_status['backup']['full_upload'])->toBeNull();
});

test('the full now button queues backup.full_now for both kinds once, and needs backup on', function () {
    [$instance] = fullAgent();
    $user = User::factory()->create();

    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/full-now")->assertSessionHas('success');
    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/full-now");

    $commands = AgentCommand::where('type', 'backup.full_now')->get();
    expect($commands)->toHaveCount(1)->and($commands[0]->args)->toBe(['kinds' => ['db', 'files']])->and($commands[0]->issued_by)->toBe($user->id);

    BackupSetting::query()->update(['enabled' => false]);
    $this->actingAs($user)->post("/app-instances/{$instance->id}/backup/full-now")->assertSessionHas('error');

    auth()->logout();
    $this->post("/app-instances/{$instance->id}/backup/full-now")->assertRedirect('/login');
});

test('the full now command is signed and delivered to the agent', function () {
    [$instance, , $key] = fullAgent();
    $this->actingAs(User::factory()->create())->post("/app-instances/{$instance->id}/backup/full-now");

    $envelope = $this->getJson('/api/agent/v1/commands/next', $this->bearer($key))->assertOk()->json();
    $payload = json_decode(base64_decode($envelope['payload']), true);

    expect($payload['type'])->toBe('backup.full_now')->and($payload['args'])->toBe(['kinds' => ['db', 'files']]);
});

test('the shop page carries full copies and downloads need a signed-in user', function () {
    $this->withoutVite();
    [$instance, , $key] = fullAgent();
    $id = fullCreate($key)->json('id');
    foreach (fullChunks() as $n => $chunk) {
        fullPutChunk($key, $id, $n, $chunk)->assertOk();
    }
    $this->postJson("/api/agent/v1/backup/fulls/{$id}/complete", [], $this->bearer($key))->assertOk();
    $user = User::factory()->create();

    $this->actingAs($user)->get("/app-instances/{$instance->id}")->assertOk()->assertInertia(fn ($page) => $page
        ->component('AppInstances/Show')->where('backup.fulls.0.id', $id)->where('backup.fulls.0.status', 'complete')
        ->missing('backup.fulls.0.path')->where('backup.full_every_days', 7)->where('backup.full_hour', 3)
        ->where('backup.shadow.enabled', false));

    $url = "/app-instances/{$instance->id}/backup/fulls/{$id}/download";
    $this->actingAs($user)->get($url)->assertOk()->assertDownload('db-nemis-20261218-010003.sql.gz');

    auth()->logout();
    $this->get($url)->assertRedirect('/login');
});

test('the shadow database takes the shop database charset sent with the db copy', function () {
    $full = new \App\Models\BackupFull(['db_charset' => 'latin1', 'db_collation' => 'latin1_swedish_ci']);
    expect(\App\Services\Backup\ShadowDatabase::databaseDefaults($full))->toBe('CHARACTER SET latin1 COLLATE latin1_swedish_ci');

    $unknown = new \App\Models\BackupFull(['db_charset' => null]);
    expect(\App\Services\Backup\ShadowDatabase::databaseDefaults($unknown))->toBe('CHARACTER SET utf8mb4');

    $bad = new \App\Models\BackupFull(['db_charset' => 'x; DROP', 'db_collation' => 'y']);
    expect(\App\Services\Backup\ShadowDatabase::databaseDefaults($bad))->toBe('CHARACTER SET utf8mb4');
});
