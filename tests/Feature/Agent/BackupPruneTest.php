<?php

use App\Models\AppInstance;
use App\Models\BackupFull;
use App\Models\BackupPiece;
use App\Models\BackupRestore;
use App\Models\BackupSetting;
use Illuminate\Console\Scheduling\Schedule;
use Illuminate\Support\Facades\Event;

beforeEach(function () {
    $this->backupRoot = sys_get_temp_dir().'/backup-prune-test-'.uniqid();
    config(['agent.backup_root' => $this->backupRoot]);
    Event::fake([\App\Events\BackupStatusUpdated::class]);
});

afterEach(function () {
    if (is_dir($this->backupRoot)) {
        exec('rm -rf '.escapeshellarg($this->backupRoot));
    }
});

function pruneInstance(string $epoch = 'e2'): AppInstance
{
    $instance = AppInstance::factory()->create(['app_id' => 'nemis']);
    BackupSetting::create(['app_instance_id' => $instance->id, 'enabled' => true, 'interval_minutes' => 30, 'epoch' => $epoch, 'enabled_at' => now()]);

    return $instance;
}

function pruneFile(string $relative, string $content = 'x'): string
{
    $path = test()->backupRoot.'/'.$relative;
    @mkdir(dirname($path), 0777, true);
    file_put_contents($path, $content);

    return $relative;
}

function pruneFull(AppInstance $instance, string $kind, string $epoch, string $madeAt, string $binlog = 'binlog.000100', string $status = 'complete', ?string $lastChunkAt = null): BackupFull
{
    $full = BackupFull::create([
        'app_instance_id' => $instance->id, 'epoch' => $epoch, 'kind' => $kind, 'status' => $status, 'size' => 1,
        'sha256' => hash('sha256', uniqid('', true)), 'chunk_size' => 1, 'chunks' => 1, 'binlog_file' => $kind === 'db' ? $binlog : '',
        'made_at' => $madeAt, 'received_at' => $status === 'complete' ? $madeAt : null, 'last_chunk_at' => $lastChunkAt,
    ]);

    if ($status === 'complete') {
        $full->update(['path' => pruneFile("nemis/{$epoch}/fulls/{$full->id}.dat")]);
    } else {
        pruneFile("nemis/{$epoch}/fulls/{$full->id}/chunks/000000");
    }

    return $full->fresh();
}

function prunePiece(AppInstance $instance, string $epoch, int $seq, string $binlog): BackupPiece
{
    return BackupPiece::create([
        'app_instance_id' => $instance->id, 'epoch' => $epoch, 'seq' => $seq, 'binlog_file' => $binlog,
        'sha256' => str_repeat('a', 64), 'chain' => str_repeat('b', 64), 'size' => 1, 'raw_size' => 1,
        'path' => pruneFile("nemis/{$epoch}/pieces/".sprintf('%08d', $seq)."-{$binlog}.gz"), 'received_at' => now(),
    ]);
}

test('it keeps the newest 4 db copies and 4 files copies over all epochs and deletes older rows and files', function () {
    $instance = pruneInstance();
    $db = [];
    foreach (range(1, 6) as $i) { // 6 db copies over two epochs, oldest first
        $db[$i] = pruneFull($instance, 'db', $i <= 2 ? 'e1' : 'e2', now()->subDays(10 - $i)->toDateTimeString(), 'binlog.0001'.sprintf('%02d', $i));
    }
    $files = [];
    foreach (range(1, 5) as $i) {
        $files[$i] = pruneFull($instance, 'files', 'e2', now()->subDays(10 - $i)->toDateTimeString());
    }

    $this->artisan('backup:prune')->assertSuccessful()->expectsOutputToContain('3 full copy');

    expect(BackupFull::where('kind', 'db')->count())->toBe(4)->and(BackupFull::where('kind', 'files')->count())->toBe(4);
    foreach ([1, 2] as $i) {
        expect(BackupFull::find($db[$i]->id))->toBeNull()->and(is_file($this->backupRoot.'/'.$db[$i]->path))->toBeFalse();
    }
    expect(BackupFull::find($files[1]->id))->toBeNull()->and(is_file($this->backupRoot.'/'.$files[1]->path))->toBeFalse()
        ->and(is_file($this->backupRoot.'/'.$db[3]->path))->toBeTrue()->and(is_file($this->backupRoot.'/'.$files[2]->path))->toBeTrue();
});

test('failed copies do not count towards the 4 kept copies', function () {
    $instance = pruneInstance();
    foreach (range(1, 4) as $i) {
        pruneFull($instance, 'db', 'e2', now()->subDays(10 - $i)->toDateTimeString());
    }
    pruneFull($instance, 'db', 'e2', now()->subDay()->toDateTimeString(), status: 'failed', lastChunkAt: now()->toDateTimeString());

    $this->artisan('backup:prune')->assertSuccessful();

    expect(BackupFull::where('status', 'complete')->count())->toBe(4)->and(BackupFull::where('status', 'failed')->count())->toBe(1);
});

test('pieces before the oldest kept copy of their epoch are deleted, newer ones stay', function () {
    $instance = pruneInstance();
    pruneFull($instance, 'db', 'e2', now()->subDays(5)->toDateTimeString(), 'binlog.000105');
    pruneFull($instance, 'db', 'e2', now()->subDays(1)->toDateTimeString(), 'binlog.000110');
    foreach (range(1, 12) as $i) { // files binlog.000101 .. binlog.000112
        prunePiece($instance, 'e2', $i, 'binlog.0001'.sprintf('%02d', $i));
    }

    $this->artisan('backup:prune')->assertSuccessful()->expectsOutputToContain('4 piece');

    expect(BackupPiece::orderBy('seq')->pluck('seq')->all())->toBe([5, 6, 7, 8, 9, 10, 11, 12])
        ->and(is_file($this->backupRoot.'/nemis/e2/pieces/00000004-binlog.000104.gz'))->toBeFalse()
        ->and(is_file($this->backupRoot.'/nemis/e2/pieces/00000005-binlog.000105.gz'))->toBeTrue();
});

test('all pieces of an old epoch without a kept copy are deleted, with its empty folders', function () {
    $instance = pruneInstance('e2');
    pruneFull($instance, 'db', 'e2', now()->subDay()->toDateTimeString(), 'binlog.000010');
    prunePiece($instance, 'e1', 1, 'binlog.000001');
    prunePiece($instance, 'e1', 2, 'binlog.000002');
    prunePiece($instance, 'e2', 1, 'binlog.000010');

    $this->artisan('backup:prune')->assertSuccessful();

    expect(BackupPiece::where('epoch', 'e1')->count())->toBe(0)->and(BackupPiece::where('epoch', 'e2')->count())->toBe(1)
        ->and(is_dir($this->backupRoot.'/nemis/e1'))->toBeFalse();
});

test('the current epoch keeps its pieces while it has no complete db copy yet, or one is uploading', function () {
    $instance = pruneInstance('e2');
    pruneFull($instance, 'db', 'e1', now()->subDays(3)->toDateTimeString(), 'binlog.000001'); // some older copy exists
    prunePiece($instance, 'e2', 1, 'binlog.000020');
    prunePiece($instance, 'e3', 1, 'binlog.000030');
    pruneFull($instance, 'db', 'e3', now()->subHour()->toDateTimeString(), status: 'uploading', lastChunkAt: now()->toDateTimeString());

    $this->artisan('backup:prune')->assertSuccessful();

    expect(BackupPiece::where('epoch', 'e2')->count())->toBe(1)->and(BackupPiece::where('epoch', 'e3')->count())->toBe(1);
});

test('nothing is deleted while the instance has no complete db copy', function () {
    $instance = pruneInstance('e2');
    foreach (range(1, 6) as $i) {
        pruneFull($instance, 'files', 'e2', now()->subDays(10 - $i)->toDateTimeString());
    }
    prunePiece($instance, 'e1', 1, 'binlog.000001');
    prunePiece($instance, 'e2', 1, 'binlog.000002');

    $this->artisan('backup:prune')->assertSuccessful();

    expect(BackupFull::count())->toBe(6)->and(BackupPiece::count())->toBe(2);
});

test('uploading copies without a new chunk for 48 hours are deleted with their chunks', function () {
    $instance = pruneInstance();
    pruneFull($instance, 'db', 'e2', now()->subDay()->toDateTimeString()); // complete: gives the instance a db copy
    $stale = pruneFull($instance, 'db', 'e2', now()->subDays(3)->toDateTimeString(), status: 'uploading', lastChunkAt: now()->subHours(49)->toDateTimeString());
    $fresh = pruneFull($instance, 'files', 'e2', now()->subDays(3)->toDateTimeString(), status: 'uploading', lastChunkAt: now()->subHours(47)->toDateTimeString());

    $this->artisan('backup:prune')->assertSuccessful()->expectsOutputToContain('1 stale upload');

    expect(BackupFull::find($stale->id))->toBeNull()
        ->and(is_dir($this->backupRoot."/nemis/e2/fulls/{$stale->id}"))->toBeFalse()
        ->and(BackupFull::find($fresh->id))->not->toBeNull()
        ->and(is_file($this->backupRoot."/nemis/e2/fulls/{$fresh->id}/chunks/000000"))->toBeTrue();
});

test('stale uploads are cleaned even when there is no complete db copy', function () {
    $instance = pruneInstance();
    $stale = pruneFull($instance, 'db', 'e2', now()->subDays(3)->toDateTimeString(), status: 'uploading', lastChunkAt: now()->subHours(60)->toDateTimeString());

    $this->artisan('backup:prune')->assertSuccessful();

    expect(BackupFull::find($stale->id))->toBeNull();
});

test('restore files older than 3 days are deleted, newer ones stay', function () {
    $instance = pruneInstance();
    $make = function (string $status, $createdAt) use ($instance) {
        $restore = BackupRestore::create(['app_instance_id' => $instance->id, 'status' => $status, 'size' => 1, 'sha256' => str_repeat('a', 64)]);
        $restore->forceFill(['path' => pruneFile("nemis/restores/{$restore->id}.sql.gz"), 'created_at' => $createdAt])->save();

        return $restore;
    };

    $old = $make('ready', now()->subDays(4));
    $oldRestored = $make('restored', now()->subDays(5));
    $recent = $make('ready', now()->subDays(2));

    $this->artisan('backup:prune')->assertSuccessful()->expectsOutputToContain('2 restore file');

    expect(is_file($this->backupRoot."/nemis/restores/{$old->id}.sql.gz"))->toBeFalse()
        ->and($old->fresh()->status)->toBe('expired')->and($old->fresh()->path)->toBeNull()
        ->and($oldRestored->fresh()->status)->toBe('restored')->and($oldRestored->fresh()->path)->toBeNull()
        ->and(is_file($this->backupRoot."/nemis/restores/{$recent->id}.sql.gz"))->toBeTrue()
        ->and($recent->fresh()->status)->toBe('ready');
});

test('prune is idempotent and broadcasts the new state', function () {
    $instance = pruneInstance();
    foreach (range(1, 5) as $i) {
        pruneFull($instance, 'db', 'e2', now()->subDays(10 - $i)->toDateTimeString());
    }

    $this->artisan('backup:prune')->assertSuccessful();
    Event::assertDispatched(\App\Events\BackupStatusUpdated::class, fn ($e) => count($e->backup['fulls']) === 4);

    $this->artisan('backup:prune')->assertSuccessful()->expectsOutputToContain('0 full copy');
    expect(BackupFull::count())->toBe(4);
});

test('backup:prune is scheduled daily', function () {
    $event = collect(app(Schedule::class)->events())->first(fn ($e) => str_contains($e->command, 'backup:prune'));

    expect($event)->not->toBeNull()->and($event->expression)->toMatch('/^\d+ \d+ \* \* \*$/');
});
