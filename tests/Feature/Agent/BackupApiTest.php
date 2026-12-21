<?php

use App\Events\BackupStatusUpdated;
use App\Models\BackupPiece;
use App\Models\BackupSetting;
use Illuminate\Support\Facades\Event;

// Hand-computed vector: sha256("piece-one-bytes"), chain_1 = sha256("" . sha_1), chain_2 = sha256(chain_1 . sha_2)
const BK_BODY1 = 'piece-one-bytes';
const BK_SHA1 = '7ef0b5f50d1582595952f6c73b7f25a228d3f49ce383c442ccba099d6509e953';
const BK_CHAIN1 = '757336759e8fdc145ce168d494361018586c8b86fa5a1a7449b9cf4fc23836cc';
const BK_BODY2 = 'piece-two-bytes';
const BK_SHA2 = '565e0a6fab810abf6c9d8d9a89dc283a20ba29087a2815ebc3551ed3993e07d1';
const BK_CHAIN2 = 'ad8c94f6a922edd10f9dc5105d46fef070bb121c8909df806740307c528ebac7';

beforeEach(function () {
    $this->backupRoot = sys_get_temp_dir().'/backup-test-'.uniqid();
    config(['agent.backup_root' => $this->backupRoot]);
    Event::fake([BackupStatusUpdated::class]);
});

afterEach(function () {
    if (is_dir($this->backupRoot)) {
        exec('rm -rf '.escapeshellarg($this->backupRoot));
    }
});

/** @return array{0: \App\Models\AppInstance, 1: \App\Models\Agent, 2: string} */
function backupAgent(bool $enabled = true): array
{
    [$instance, $agent, $key] = test()->enrolledAgent(['app_id' => 'nemis']);

    if ($enabled) {
        BackupSetting::create([
            'app_instance_id' => $instance->id, 'enabled' => true, 'interval_minutes' => 30,
            'epoch' => 'epoch-1', 'enabled_at' => now(),
        ]);
    }

    return [$instance, $agent, $key];
}

/** @param  array<string, string>  $headers */
function backupPut(string $key, int $seq, string $body, array $headers = [], ?string $sha = null)
{
    $headers = array_merge([
        'Authorization' => 'Bearer '.$key,
        'Content-Type' => 'application/octet-stream',
        'X-Backup-Epoch' => 'epoch-1',
        'X-Piece-Sha256' => $sha ?? hash('sha256', $body),
        'X-Binlog-File' => 'binlog.000318',
        'X-Gtid-From' => '[0-1-100]',
        'X-Gtid-To' => '[0-1-200]',
        'X-Raw-Size' => '4096',
        'X-Prev-Chain' => '',
    ], $headers);

    $server = test()->transformHeadersToServerVars($headers);

    return test()->call('PUT', "/api/agent/v1/backup/pieces/{$seq}", [], [], [], $server, $body);
}

test('backup endpoints need the agent key', function () {
    $this->getJson('/api/agent/v1/backup/head')->assertUnauthorized();
    $this->call('PUT', '/api/agent/v1/backup/pieces/1', [], [], [], [], 'x')->assertUnauthorized();
});

test('head of an instance that never enabled backup', function () {
    [, , $key] = backupAgent(false);

    $this->getJson('/api/agent/v1/backup/head', $this->bearer($key))
        ->assertOk()
        ->assertExactJson([
            'enabled' => false, 'epoch' => null, 'interval_minutes' => 30, 'full_every_days' => 7, 'full_hour' => 3,
            'last_seq' => 0, 'last_chain' => '', 'last_gtid_to' => '', 'last_verify' => null,
        ]);
});

test('head reports the last stored piece of the current epoch', function () {
    [, , $key] = backupAgent();
    backupPut($key, 1, BK_BODY1)->assertCreated();

    $this->getJson('/api/agent/v1/backup/head', $this->bearer($key))
        ->assertOk()
        ->assertExactJson([
            'enabled' => true, 'epoch' => 'epoch-1', 'interval_minutes' => 30, 'full_every_days' => 7, 'full_hour' => 3,
            'last_seq' => 1, 'last_chain' => BK_CHAIN1, 'last_gtid_to' => '[0-1-200]', 'last_verify' => null,
        ]);
});

test('two pieces are stored with the hand computed chain and files on disk', function () {
    [$instance, , $key] = backupAgent();

    $first = backupPut($key, 1, BK_BODY1)->assertCreated();
    $first->assertJson(['seq' => 1, 'sha256' => BK_SHA1, 'chain' => BK_CHAIN1, 'status' => 'stored']);
    expect($first->json('received_at'))->toMatch('/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/');

    backupPut($key, 2, BK_BODY2, [
        'X-Binlog-File' => 'binlog.000319', 'X-Gtid-From' => '[0-1-200]', 'X-Gtid-To' => '[0-1-300]', 'X-Prev-Chain' => BK_CHAIN1,
    ])->assertCreated()->assertJson(['seq' => 2, 'sha256' => BK_SHA2, 'chain' => BK_CHAIN2, 'status' => 'stored']);

    $one = $this->backupRoot.'/nemis/epoch-1/pieces/00000001-binlog.000318.gz';
    $two = $this->backupRoot.'/nemis/epoch-1/pieces/00000002-binlog.000319.gz';
    expect(file_get_contents($one))->toBe(BK_BODY1)
        ->and(file_get_contents($two))->toBe(BK_BODY2);
    expect(glob($this->backupRoot.'/nemis/.tmp/*'))->toBe([]);

    $row = BackupPiece::where('app_instance_id', $instance->id)->where('seq', 2)->firstOrFail();
    expect($row->chain)->toBe(BK_CHAIN2)
        ->and($row->size)->toBe(strlen(BK_BODY2))
        ->and($row->raw_size)->toBe(4096)
        ->and($row->gtid_from)->toBe('[0-1-200]')
        ->and($row->path)->toBe('nemis/epoch-1/pieces/00000002-binlog.000319.gz');
});

test('storing a piece broadcasts the backup status with the latest piece', function () {
    [$instance, , $key] = backupAgent();
    backupPut($key, 1, BK_BODY1)->assertCreated();

    Event::assertDispatched(BackupStatusUpdated::class, fn ($e) => $e->instanceId === $instance->id
        && $e->backup['latest_piece']['seq'] === 1
        && $e->backup['last_seq'] === 1
        && array_key_exists('health', $e->backup)
        && ! array_key_exists('path', $e->backup['latest_piece']));
});

test('check 1: the epoch must be the current one', function () {
    [, , $key] = backupAgent();

    backupPut($key, 1, BK_BODY1, ['X-Backup-Epoch' => 'old-epoch'])
        ->assertStatus(409)->assertExactJson(['error' => 'wrong_epoch', 'epoch' => 'epoch-1']);
});

test('check 1: an instance that never enabled backup has no epoch', function () {
    [, , $key] = backupAgent(false);

    backupPut($key, 1, BK_BODY1)->assertStatus(409)->assertJson(['error' => 'wrong_epoch', 'epoch' => null]);
});

test('the epoch is checked before the body hash', function () {
    [, , $key] = backupAgent();

    backupPut($key, 1, BK_BODY1, ['X-Backup-Epoch' => 'nope'], sha: str_repeat('0', 64))->assertStatus(409);
});

test('check 2: a wrong body hash is refused and nothing is stored', function () {
    [, , $key] = backupAgent();

    backupPut($key, 1, BK_BODY1, sha: str_repeat('a', 64))->assertStatus(422)->assertExactJson(['error' => 'sha_mismatch']);

    expect(BackupPiece::count())->toBe(0);
    expect(glob($this->backupRoot.'/nemis/.tmp/*'))->toBe([]);
});

test('check 3: the same piece again is idempotent', function () {
    [, , $key] = backupAgent();
    $created = backupPut($key, 1, BK_BODY1)->assertCreated()->json();

    $again = backupPut($key, 1, BK_BODY1)->assertOk()->json();

    expect($again)->toBe(array_merge($created, ['status' => 'already_stored']));
    expect(BackupPiece::count())->toBe(1);
});

test('check 3: the same seq with other bytes is a conflict', function () {
    [, , $key] = backupAgent();
    backupPut($key, 1, BK_BODY1)->assertCreated();

    backupPut($key, 1, BK_BODY2)->assertStatus(409)->assertExactJson(['error' => 'seq_conflict']);
    expect(file_get_contents($this->backupRoot.'/nemis/epoch-1/pieces/00000001-binlog.000318.gz'))->toBe(BK_BODY1);
});

test('check 4: seq must follow the last stored one', function () {
    [, , $key] = backupAgent();

    backupPut($key, 2, BK_BODY2)->assertStatus(409)->assertExactJson(['error' => 'unexpected_seq', 'expected_seq' => 1]);
    backupPut($key, 0, BK_BODY2)->assertStatus(409)->assertJson(['error' => 'unexpected_seq', 'expected_seq' => 1]);

    backupPut($key, 1, BK_BODY1)->assertCreated();
    backupPut($key, 5, BK_BODY2)->assertStatus(409)->assertExactJson(['error' => 'unexpected_seq', 'expected_seq' => 2]);
});

test('check 5: a gap in the GTID list is refused', function () {
    [, , $key] = backupAgent();
    backupPut($key, 1, BK_BODY1)->assertCreated();

    backupPut($key, 2, BK_BODY2, ['X-Gtid-From' => '[0-1-999]', 'X-Prev-Chain' => BK_CHAIN1])
        ->assertStatus(409)->assertExactJson(['error' => 'gtid_gap']);
});

test('check 5: a different chain is refused', function () {
    [, , $key] = backupAgent();
    backupPut($key, 1, BK_BODY1)->assertCreated();

    backupPut($key, 2, BK_BODY2, ['X-Gtid-From' => '[0-1-200]', 'X-Prev-Chain' => str_repeat('b', 64)])
        ->assertStatus(409)->assertExactJson(['error' => 'chain_mismatch']);

    expect(BackupPiece::count())->toBe(1);
});

test('the gtid gap is reported before the chain mismatch', function () {
    [, , $key] = backupAgent();
    backupPut($key, 1, BK_BODY1)->assertCreated();

    backupPut($key, 2, BK_BODY2, ['X-Gtid-From' => '[x]', 'X-Prev-Chain' => 'wrong'])
        ->assertStatus(409)->assertJson(['error' => 'gtid_gap']);
});

test('a piece over the size limit is refused with 413 and leaves nothing behind', function () {
    config(['agent.backup_max_piece_mb' => 1]);
    [, , $key] = backupAgent();
    $big = str_repeat('x', 1048576 + 10);

    backupPut($key, 1, $big)->assertStatus(413)->assertJson(['error' => 'too_large']);

    expect(BackupPiece::count())->toBe(0);
    expect(glob($this->backupRoot.'/nemis/.tmp/*'))->toBe([]);
    expect(glob($this->backupRoot.'/nemis/epoch-1/pieces/*'))->toBeEmpty();
});

test('a piece exactly at the limit is accepted', function () {
    config(['agent.backup_max_piece_mb' => 1]);
    [, , $key] = backupAgent();

    backupPut($key, 1, str_repeat('x', 1048576))->assertCreated();
});

test('binlog_file can never escape the piece folder', function (string $name) {
    [, , $key] = backupAgent();

    backupPut($key, 1, BK_BODY1, ['X-Binlog-File' => $name])
        ->assertStatus(422)->assertExactJson(['error' => 'invalid_headers']);

    expect(BackupPiece::count())->toBe(0);
    expect(glob($this->backupRoot.'/nemis/epoch-1/pieces/*'))->toBeEmpty();
    expect(file_exists($this->backupRoot.'/passwd'))->toBeFalse();
})->with([
    'parent traversal' => '../../passwd',
    'slash' => 'a/b',
    'backslash' => 'a\\b',
    'dot dot' => '..',
    'hidden' => '.hidden',
    'space' => 'bin log',
    'null byte' => "binlog\0.000001",
    'empty' => '',
]);

test('a missing or bad raw size is refused', function () {
    [, , $key] = backupAgent();

    backupPut($key, 1, BK_BODY1, ['X-Raw-Size' => 'abc'])->assertStatus(422)->assertJson(['error' => 'invalid_headers']);
    backupPut($key, 1, BK_BODY1, ['X-Raw-Size' => '-5'])->assertStatus(422)->assertJson(['error' => 'invalid_headers']);
});

test('an unsafe app id is sanitised in the storage path', function () {
    [$instance, , $key] = backupAgent();
    $instance->update(['app_id' => '../evil']);

    backupPut($key, 1, BK_BODY1)->assertCreated();

    $row = BackupPiece::firstOrFail();
    expect($row->path)->toStartWith('.._evil/')->not->toContain('../')
        ->and(file_exists($this->backupRoot.'/'.$row->path))->toBeTrue();
});

test('pieces of one instance never touch another instance', function () {
    [, , $key] = backupAgent();
    [$other, , $otherKey] = $this->enrolledAgent(['app_id' => 'other']);
    BackupSetting::create(['app_instance_id' => $other->id, 'enabled' => true, 'epoch' => 'epoch-1', 'enabled_at' => now()]);

    backupPut($key, 1, BK_BODY1)->assertCreated();
    backupPut($otherKey, 1, BK_BODY2)->assertCreated()->assertJson(['sha256' => BK_SHA2, 'chain' => hash('sha256', BK_SHA2)]);

    expect(BackupPiece::count())->toBe(2);
});
