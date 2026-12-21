<?php

use App\Events\BackupStatusUpdated;
use App\Mail\BackupAlertMail;
use App\Models\AppInstance;
use App\Models\BackupAlert;
use App\Models\BackupFull;
use App\Models\BackupPiece;
use App\Models\BackupSetting;
use App\Models\BackupVerification;
use App\Models\User;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\Event;
use Illuminate\Support\Facades\Mail;

beforeEach(function () {
    Mail::fake();
    Event::fake([BackupStatusUpdated::class]);
    Cache::flush();
    config(['agent.backup.alert_emails' => 'ops@example.com, not-an-email, boss@example.com', 'agent.backup.alert_silent_hours' => 12]);
});

/** A shop with backup on and everything healthy: fresh heartbeat, fresh piece, fresh full copy. */
function alShop(array $backup = ['state' => 'active'], array $setting = []): array
{
    [$instance, $agent] = test()->enrolledAgent(['app_id' => 'nemis', 'app_name' => 'فرع النميس']);
    $agent->update(['last_status' => ['backup' => $backup], 'last_heartbeat_at' => now()]);
    BackupSetting::create($setting + [
        'app_instance_id' => $instance->id, 'enabled' => true, 'interval_minutes' => 30, 'epoch' => 'e1', 'enabled_at' => now()->subHour(),
        'full_every_days' => 7, 'shadow_state' => 'in_sync',
    ]);
    alPiece($instance, now());
    alFull($instance, now());

    return [$instance->fresh(), $agent];
}

function alPiece(AppInstance $instance, $at): BackupPiece
{
    $seq = (int) BackupPiece::where('app_instance_id', $instance->id)->max('seq') + 1;

    return BackupPiece::create([
        'app_instance_id' => $instance->id, 'epoch' => 'e1', 'seq' => $seq, 'binlog_file' => "binlog.{$seq}", 'gtid_from' => '', 'gtid_to' => '',
        'sha256' => str_repeat('a', 64), 'chain' => str_repeat('b', 64), 'size' => 1, 'raw_size' => 1, 'path' => "p/{$seq}.gz", 'received_at' => $at,
    ]);
}

function alFull(AppInstance $instance, $at): BackupFull
{
    return BackupFull::create([
        'app_instance_id' => $instance->id, 'epoch' => 'e1', 'kind' => 'db', 'status' => 'complete', 'size' => 1, 'sha256' => bin2hex(random_bytes(32)),
        'chunk_size' => 1, 'chunks' => 1, 'binlog_file' => 'binlog.1', 'binlog_pos' => 4, 'gtid_pos' => '[]', 'made_at' => $at, 'received_at' => $at, 'path' => 'p/full.gz',
    ]);
}

function alRun(): void
{
    test()->artisan('backup:alerts')->assertSuccessful();
}

function alVerification(AppInstance $instance, string $status, array $differing = [], ?string $error = null): BackupVerification
{
    return BackupVerification::create([
        'app_instance_id' => $instance->id, 'command_id' => (string) \Illuminate\Support\Str::uuid(), 'epoch' => 'e1', 'snapshot_file' => 'binlog.9',
        'shop_result' => ['orders' => ['rows' => 1, 'crc' => 1]], 'status' => $status, 'differing' => $differing, 'error' => $error, 'checked_at' => now(),
    ]);
}

/** Assert how many start and recovery mails went out so far. */
function alMails(int $started, int $recovered): void
{
    $sent = Mail::sent(BackupAlertMail::class);

    expect($sent->filter(fn ($m) => ! $m->recovered)->count())->toBe($started)
        ->and($sent->filter(fn ($m) => $m->recovered)->count())->toBe($recovered);
}

test('a healthy shop has no alerts and sends no mail', function () {
    alShop();

    alRun();

    expect(BackupAlert::count())->toBe(0);
    Mail::assertNothingSent();
});

test('behind: starts after the red threshold while the agent is online, one mail, no repeat, recovers with a piece', function () {
    [$instance, $agent] = alShop(['state' => 'active'], ['enabled_at' => now()->subHours(6)]);
    BackupPiece::query()->delete();
    alPiece($instance, now()->subMinutes(100)); // under the 2 h threshold
    alRun();
    expect(BackupAlert::count())->toBe(0);

    BackupPiece::query()->update(['received_at' => now()->subMinutes(125)]);
    alRun();

    $alert = BackupAlert::firstOrFail();
    expect($alert->key)->toBe('behind')->and($alert->resolved_at)->toBeNull()->and($alert->notified_at)->not->toBeNull()
        ->and($alert->detail)->toContain('آخر نسخة احتياطية');
    alMails(1, 0);
    Mail::assertSent(BackupAlertMail::class, fn ($m) => $m->hasTo('ops@example.com') && $m->hasTo('boss@example.com') && ! $m->hasTo('not-an-email'));

    alRun();
    alRun();
    alMails(1, 0); // never repeats

    alPiece($instance, now());
    alRun();

    expect($alert->fresh()->resolved_at)->not->toBeNull()->and($alert->fresh()->resolved_notified_at)->not->toBeNull();
    alMails(1, 1);
    alRun();
    alMails(1, 1);
    expect(BackupAlert::count())->toBe(1);
});

test('behind: the threshold stretches with the interval and an offline agent does not raise it', function () {
    [$instance, $agent] = alShop(['state' => 'active'], ['interval_minutes' => 60, 'enabled_at' => now()->subDay()]);
    BackupPiece::query()->update(['received_at' => now()->subMinutes(140)]); // 2 x 60 + 30 = 150 minutes
    alRun();
    expect(BackupAlert::count())->toBe(0);

    BackupPiece::query()->update(['received_at' => now()->subMinutes(155)]);
    $agent->update(['last_heartbeat_at' => now()->subMinutes(5)]); // offline (> 90 s): the silent alert is for that
    alRun();
    expect(BackupAlert::count())->toBe(0);

    $agent->update(['last_heartbeat_at' => now()]);
    alRun();
    expect(BackupAlert::firstOrFail()->key)->toBe('behind');
});

test('silent: no heartbeat for more than the configured hours, recovers when a heartbeat arrives', function () {
    [$instance, $agent] = alShop();
    $agent->update(['last_heartbeat_at' => now()->subHours(11)]);
    alRun();
    expect(BackupAlert::count())->toBe(0); // shops close at night

    $agent->update(['last_heartbeat_at' => now()->subHours(13)]);
    alRun();
    expect(BackupAlert::where('key', 'silent')->count())->toBe(1);
    alMails(1, 0);
    alRun();
    alMails(1, 0);

    $agent->update(['last_heartbeat_at' => now()]);
    alRun();
    expect(BackupAlert::where('key', 'silent')->firstOrFail()->resolved_at)->not->toBeNull();
    alMails(1, 1);

    config(['agent.backup.alert_silent_hours' => 3]);
    $agent->update(['last_heartbeat_at' => now()->subHours(4)]);
    alRun();
    expect(BackupAlert::where('key', 'silent')->count())->toBe(2); // a new problem is a new alert and mail
    alMails(2, 1);
});

test('chain: error or chain_mismatch for more than 30 minutes, nothing for a short flap', function () {
    [$instance, $agent] = alShop(['state' => 'chain_mismatch', 'last_error' => 'chain differs']);

    alRun();
    expect(BackupAlert::count())->toBe(0);

    $this->travel(20)->minutes();
    $agent->update(['last_heartbeat_at' => now()]);
    alRun();
    expect(BackupAlert::count())->toBe(0);

    $agent->update(['last_status' => ['backup' => ['state' => 'active']]]); // flapped back before 30 minutes
    alRun();
    $agent->update(['last_status' => ['backup' => ['state' => 'error', 'last_error' => 'disk full']]]);
    alRun();
    $this->travel(20)->minutes(); // the 30 minutes restart at the second failure
    $agent->update(['last_heartbeat_at' => now()]);
    alPiece($instance, now());
    alRun();
    expect(BackupAlert::count())->toBe(0);
    alMails(0, 0);

    $this->travel(11)->minutes();
    $agent->update(['last_heartbeat_at' => now()]);
    alPiece($instance, now());
    alRun();

    $alert = BackupAlert::firstOrFail();
    expect($alert->key)->toBe('chain')->and($alert->detail)->toContain('disk full')
        ->and($alert->started_at->diffInMinutes(now(), true))->toBeGreaterThan(30)->toBeLessThan(33); // since the first sight of the error
    alMails(1, 0);
    alRun();
    alMails(1, 0);

    $agent->update(['last_status' => ['backup' => ['state' => 'active']]]);
    alRun();
    expect($alert->fresh()->resolved_at)->not->toBeNull();
    alMails(1, 1);
});

test('full_copy: no complete db copy for more than full_every_days + 1 days, recovers when a copy completes', function () {
    [$instance] = alShop();
    BackupFull::query()->update(['received_at' => now()->subDays(7)->subHours(20)]);
    alRun();
    expect(BackupAlert::count())->toBe(0); // 8 days is the limit for a 7 day schedule

    BackupFull::query()->update(['received_at' => now()->subDays(8)->subHour()]);
    alRun();
    $alert = BackupAlert::firstOrFail();
    expect($alert->key)->toBe('full_copy')->and($alert->detail)->toContain('آخر نسخة كاملة');
    alMails(1, 0);
    alRun();
    alMails(1, 0);

    alFull($instance, now());
    alRun();
    expect($alert->fresh()->resolved_at)->not->toBeNull();
    alMails(1, 1);
});

test('full_copy: a shop that never made a copy is late once enabled_at is old enough', function () {
    [$instance] = alShop(['state' => 'active'], ['enabled_at' => now()->subDays(9)]);
    BackupFull::query()->delete();
    BackupPiece::query()->update(['received_at' => now()]);

    alRun();

    $alert = BackupAlert::firstOrFail();
    expect($alert->key)->toBe('full_copy')->and($alert->detail)->toContain('لا توجد نسخة كاملة');
});

test('verify: a mismatch is sent at once, a later match recovers, a second mismatch while open does not repeat', function () {
    [$instance] = alShop();
    alVerification($instance, 'mismatch', [['table' => 'orders', 'shop_rows' => 3, 'shadow_rows' => 4, 'shop_crc' => 1, 'shadow_crc' => 1], ['table' => 'items', 'shop_rows' => null, 'shadow_rows' => 2, 'shop_crc' => null, 'shadow_crc' => 2]]);

    alRun();

    $alert = BackupAlert::firstOrFail();
    expect($alert->key)->toBe('verify')->and($alert->detail)->toContain('orders')->toContain('items');
    alMails(1, 0);

    $this->travel(10)->minutes();
    $second = alVerification($instance, 'mismatch', [['table' => 'orders', 'shop_rows' => 3, 'shadow_rows' => 5, 'shop_crc' => 1, 'shadow_crc' => 1]]);
    alRun();
    alMails(1, 0);
    expect(BackupAlert::count())->toBe(1)->and($alert->fresh()->detail)->toContain('1 جدول'); // the page text is refreshed, no mail

    $this->travel(10)->minutes();
    alVerification($instance, 'waiting_shadow');
    alRun();
    expect($alert->fresh()->resolved_at)->toBeNull(); // waiting is not a recovery

    $this->travel(10)->minutes();
    BackupVerification::where('status', 'waiting_shadow')->delete();
    alVerification($instance, 'match');
    alRun();

    expect($alert->fresh()->resolved_at)->not->toBeNull();
    alMails(1, 1);
});

test('verify: an error counts too, and a match as the latest result never alerts', function () {
    [$instance] = alShop();
    alVerification($instance, 'match');
    alRun();
    expect(BackupAlert::count())->toBe(0);

    $this->travel(1)->minutes();
    alVerification($instance, 'error', error: 'ملف غير موجود');
    alRun();
    expect(BackupAlert::firstOrFail()->detail)->toContain('ملف غير موجود');
    alMails(1, 0);

    $this->travel(1)->minutes();
    alVerification($instance, 'match');
    alRun();
    alMails(1, 1);
});

test('shadow: error for more than 30 minutes, recovers on in_sync or behind but not while building', function () {
    config(['agent.shadow.username' => 'shadow']);
    [$instance] = alShop(['state' => 'active'], ['shadow_state' => 'error', 'shadow_error' => 'ERROR 1146 no table']);

    alRun();
    expect(BackupAlert::count())->toBe(0);

    $this->travel(31)->minutes();
    $instance->agent->update(['last_heartbeat_at' => now()]);
    alPiece($instance, now());
    alRun();
    $alert = BackupAlert::firstOrFail();
    expect($alert->key)->toBe('shadow')->and($alert->detail)->toContain('no table');
    alMails(1, 0);
    alRun();
    alMails(1, 0);

    BackupSetting::query()->update(['shadow_state' => 'building', 'shadow_error' => null]);
    alRun();
    expect($alert->fresh()->resolved_at)->toBeNull();

    BackupSetting::query()->update(['shadow_state' => 'in_sync']);
    alRun();
    expect($alert->fresh()->resolved_at)->not->toBeNull();
    alMails(1, 1);
});

test('shadow: an error is ignored while the shadow feature is off on the server', function () {
    alShop(['state' => 'active'], ['shadow_state' => 'error', 'shadow_error' => 'x']);
    $this->travel(2)->hours();
    $agent = \App\Models\Agent::first();
    $agent->update(['last_heartbeat_at' => now()]);
    BackupPiece::query()->update(['received_at' => now()]);
    BackupFull::query()->update(['received_at' => now()]);

    alRun();

    expect(BackupAlert::count())->toBe(0);
});

test('without recipients the alerts are only shown on the page, and mails start once recipients exist', function () {
    config(['agent.backup.alert_emails' => '']);
    [$instance, $agent] = alShop();
    $agent->update(['last_heartbeat_at' => now()->subHours(13)]);

    alRun();
    $alert = BackupAlert::firstOrFail();
    expect($alert->notified_at)->toBeNull();
    Mail::assertNothingSent();

    $agent->update(['last_heartbeat_at' => now()]);
    alRun();
    expect($alert->fresh()->resolved_at)->not->toBeNull();
    Mail::assertNothingSent(); // never told it started, so no «تمت المعالجة» either

    $agent->update(['last_heartbeat_at' => now()->subHours(13)]);
    alRun();
    config(['agent.backup.alert_emails' => 'ops@example.com']);
    alRun();
    alMails(1, 0);
});

test('alerts of a shop whose backup was switched off end quietly', function () {
    [$instance, $agent] = alShop();
    $agent->update(['last_heartbeat_at' => now()->subHours(13)]);
    alRun();
    alMails(1, 0);

    BackupSetting::query()->update(['enabled' => false]);
    alRun();

    expect(BackupAlert::firstOrFail()->resolved_at)->not->toBeNull();
    alMails(1, 0);
    alRun();
    alMails(1, 0);
});

test('several conditions at once send one mail each, and the mail is Arabic with the shop, the problem, since and the link', function () {
    [$instance, $agent] = alShop();
    $agent->update(['last_heartbeat_at' => now()->subHours(13)]);
    BackupFull::query()->update(['received_at' => now()->subDays(10)]);

    alRun();

    expect(BackupAlert::pluck('key')->sort()->values()->all())->toBe(['full_copy', 'silent']);
    alMails(2, 0);

    $mail = Mail::sent(BackupAlertMail::class)->first(fn ($m) => $m->alert->key === 'silent');
    $html = $mail->render();
    expect($mail->envelope()->subject)->toBe('تنبيه: انقطاع اتصال المتجر في متجر فرع النميس');
    expect($html)->toContain('dir="rtl"')->toContain('فرع النميس')->toContain('انقطاع اتصال المتجر')->toContain('المشكلة')->toContain('منذ')
        ->toContain(route('app-instances.show', $instance));

    $agent->update(['last_heartbeat_at' => now()]);
    alRun();
    $recovered = Mail::sent(BackupAlertMail::class)->first(fn ($m) => $m->recovered);
    expect($recovered->envelope()->subject)->toBe('تمت المعالجة: انقطاع اتصال المتجر في متجر فرع النميس')
        ->and($recovered->render())->toContain('تمت معالجة المشكلة');
});

test('open alerts are on the backup summary for the card and the shops list, and broadcast live', function () {
    $this->withoutVite();
    [$instance, $agent] = alShop();
    $agent->update(['last_heartbeat_at' => now()->subHours(13)]);
    $user = User::factory()->create();

    alRun();

    Event::assertDispatched(BackupStatusUpdated::class, fn ($e) => $e->instanceId === $instance->id && count($e->backup['alerts']) === 1 && $e->backup['alerts'][0]['key'] === 'silent');

    $this->actingAs($user)->get("/app-instances/{$instance->id}")->assertInertia(fn ($p) => $p
        ->has('backup.alerts', 1)->where('backup.alerts.0.title', 'انقطاع اتصال المتجر')->where('backup.alerts.0.key', 'silent'));
    $this->actingAs($user)->get('/app-instances')->assertInertia(fn ($p) => $p->has('instances.0.backup.alerts', 1));

    $agent->update(['last_heartbeat_at' => now()]);
    alRun();
    $this->actingAs($user)->get("/app-instances/{$instance->id}")->assertInertia(fn ($p) => $p->has('backup.alerts', 0));
});

test('the alerts command is safe to run with nothing configured', function () {
    $this->artisan('backup:alerts')->assertSuccessful()->expectsOutputToContain('Opened 0, resolved 0');
});
