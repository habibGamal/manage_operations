<?php

namespace App\Services\Backup;

use App\Mail\BackupAlertMail;
use App\Models\AppInstance;
use App\Models\BackupAlert;
use App\Models\BackupFull;
use App\Models\BackupPiece;
use App\Models\BackupSetting;
use App\Models\BackupVerification;
use Closure;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\Mail;
use Throwable;

/**
 * Backup alerts and their e-mails (agent-protocol 9.4).
 *
 * One row of `backup_alerts` per problem: one mail when it starts, one «تمت المعالجة» mail when it recovers,
 * nothing in between. Without recipients the alerts are only shown on the page.
 */
class BackupAlerts
{
    /** `chain` and `shadow` must last this long before they count (seconds). */
    public const GRACE_SECONDS = 1800;

    public function __construct(private BackupStatus $status, private BackupVerifier $verifier) {}

    /** @return list<string> */
    public static function recipients(): array
    {
        $list = array_map('trim', explode(',', (string) config('agent.backup.alert_emails')));

        return array_values(array_filter($list, fn (string $e) => filter_var($e, FILTER_VALIDATE_EMAIL) !== false));
    }

    /**
     * One pass: open new alerts, resolve recovered ones, send the mails that are due.
     *
     * @return array{opened: int, resolved: int, mails: int}
     */
    public function run(): array
    {
        $this->verifier->expireStale();

        $opened = 0;
        $resolved = 0;
        $changed = [];

        BackupSetting::query()->where('enabled', true)->with(['instance.agent', 'instance.openBackupAlerts'])->get()
            ->each(function (BackupSetting $setting) use (&$opened, &$resolved, &$changed) {
                $instance = $setting->instance;

                foreach ($this->conditions($instance, $setting) as $key => $condition) {
                    $open = $instance->openBackupAlerts->firstWhere('key', $key);

                    if ($open === null) {
                        if ($this->started($instance, $key, $condition)) {
                            $opened++;
                            $changed[$instance->id] = $instance;
                        }
                    } elseif (($condition['recovered'])($open)) {
                        $this->resolve($open, notify: true);
                        $resolved++;
                        $changed[$instance->id] = $instance;
                    } elseif ($key === BackupAlert::VERIFY && $condition['active'] && $open->detail !== $condition['detail']) {
                        $open->update(['detail' => $condition['detail']]); // newer result, no new mail
                    }
                }
            });

        // Backup switched off (or the shop was removed from the list): its problems are over, without a mail.
        BackupAlert::query()->whereNull('resolved_at')
            ->whereNotIn('app_instance_id', BackupSetting::query()->where('enabled', true)->select('app_instance_id'))
            ->with('instance')
            ->get()
            ->each(function (BackupAlert $alert) use (&$resolved, &$changed) {
                $this->resolve($alert, notify: false);
                $resolved++;
                $changed[$alert->app_instance_id] = $alert->instance;
            });

        $mails = $this->sendDue();

        foreach ($changed as $instance) {
            if ($instance !== null) {
                $this->status->publish($instance);
            }
        }

        return ['opened' => $opened, 'resolved' => $resolved, 'mails' => $mails];
    }

    /**
     * The six conditions of the shop. `recovered` decides when an OPEN alert of that key ends.
     *
     * @return array<string, array{active: bool, detail: string, grace: int, since?: ?Carbon, recovered: Closure(BackupAlert): bool}>
     */
    private function conditions(AppInstance $instance, BackupSetting $setting): array
    {
        $now = Carbon::now();
        $agent = $instance->agent;
        $report = is_array($agent?->last_status['backup'] ?? null) ? $agent->last_status['backup'] : [];
        $state = $report['state'] ?? null;
        $interval = (int) ($setting->interval_minutes ?: BackupSetting::DEFAULT_INTERVAL);

        // behind: no piece for longer than the red threshold of BackupHealth while the agent is online
        $lastPiece = BackupPiece::query()->where('app_instance_id', $instance->id)->where('epoch', (string) $setting->epoch)->max('received_at');
        $lastPiece = $lastPiece === null ? null : Carbon::parse($lastPiece, 'UTC');
        $reference = $lastPiece ?? $setting->enabled_at;
        $threshold = BackupHealth::overdueSeconds($interval);
        $behind = $agent !== null && $agent->isOnline() && $reference !== null && $reference->diffInSeconds($now, true) > $threshold;

        // silent: no heartbeat for more than BACKUP_ALERT_SILENT_HOURS
        $hours = max(1, (int) config('agent.backup.alert_silent_hours', 12));
        $heartbeat = $agent?->last_heartbeat_at ?? $agent?->enrolled_at;
        $silent = $agent !== null && $heartbeat !== null && $heartbeat->diffInSeconds($now, true) > $hours * 3600;

        // chain: agent state chain_mismatch or error
        $chain = in_array($state, ['chain_mismatch', 'error'], true);

        // full_copy: no complete db copy for more than full_every_days + 1 days
        $days = (int) ($setting->full_every_days ?: BackupSetting::DEFAULT_FULL_EVERY_DAYS) + 1;
        $lastFull = BackupFull::query()->where('app_instance_id', $instance->id)->where('kind', BackupFull::KIND_DB)
            ->where('status', BackupFull::COMPLETE)->max('received_at');
        $lastFull = $lastFull === null ? null : Carbon::parse($lastFull, 'UTC');
        $fullReference = $lastFull ?? $setting->enabled_at;
        $fullLate = $fullReference !== null && $fullReference->diffInSeconds($now, true) > $days * 86400;

        // verify: the latest finished check is a mismatch or an error
        $check = BackupVerification::query()->where('app_instance_id', $instance->id)
            ->where('status', '!=', BackupVerification::WAITING)->orderByDesc('id')->first();
        $verifyBad = $check !== null && $check->status !== BackupVerification::MATCH && $check->created_at->gt($now->clone()->subDays(3));

        // shadow: state error
        $shadowOn = ShadowDatabase::enabled();
        $shadowError = $shadowOn && $setting->shadow_state === ShadowDatabase::ERROR;

        return [
            BackupAlert::BEHIND => [
                'active' => $behind,
                'detail' => $lastPiece === null
                    ? 'لم تصل أي نسخة احتياطية منذ تفعيل النسخ الاحتياطي'
                    : 'آخر نسخة احتياطية وصلت في '.self::cairo($lastPiece),
                'grace' => 0,
                'recovered' => fn (BackupAlert $a) => $lastPiece !== null && $lastPiece->gte($a->started_at),
            ],
            BackupAlert::SILENT => [
                'active' => $silent,
                'detail' => 'لم يتصل المتجر بالخادم منذ أكثر من '.$hours.' ساعة'.($heartbeat !== null ? '، وآخر اتصال في '.self::cairo($heartbeat) : ''),
                'grace' => 0,
                'recovered' => fn (BackupAlert $a) => $heartbeat !== null && $heartbeat->gte($a->started_at),
            ],
            BackupAlert::CHAIN => [
                'active' => $chain,
                'detail' => 'حالة النسخ الاحتياطي في المتجر: '.($state === 'chain_mismatch' ? 'عدم تطابق سلسلة النسخ' : 'خطأ')
                    .(($report['last_error'] ?? '') !== '' ? ' ('.mb_substr((string) $report['last_error'], 0, 300).')' : ''),
                'grace' => self::GRACE_SECONDS,
                'recovered' => fn (BackupAlert $a) => $state === 'active',
            ],
            BackupAlert::FULL_COPY => [
                'active' => $fullLate,
                'detail' => $lastFull === null
                    ? 'لا توجد نسخة كاملة لقاعدة البيانات منذ تفعيل النسخ الاحتياطي'
                    : 'آخر نسخة كاملة لقاعدة البيانات اكتملت في '.self::cairo($lastFull),
                'grace' => 0,
                'recovered' => fn (BackupAlert $a) => $lastFull !== null && $lastFull->gte($a->started_at),
            ],
            BackupAlert::VERIFY => [
                'active' => $verifyBad,
                'detail' => $check === null ? '' : self::verifyDetail($check),
                'grace' => 0,
                'since' => $check?->checked_at ?? $check?->created_at,
                'recovered' => fn (BackupAlert $a) => $check !== null && $check->status === BackupVerification::MATCH
                    && ($check->checked_at ?? $check->created_at)->gte($a->started_at),
            ],
            BackupAlert::SHADOW => [
                'active' => $shadowError,
                'detail' => 'قاعدة الظل في حالة خطأ: '.mb_substr((string) $setting->shadow_error, 0, 400),
                'grace' => self::GRACE_SECONDS,
                'recovered' => fn (BackupAlert $a) => in_array(app(ShadowDatabase::class)->summary($a->instance, $setting)['state'], [ShadowDatabase::IN_SYNC, ShadowDatabase::BEHIND], true),
            ],
        ];
    }

    /**
     * Open an alert when the condition holds (and, for conditions with a grace time, has held long enough).
     *
     * @param  array<string, mixed>  $condition
     */
    private function started(AppInstance $instance, string $key, array $condition): bool
    {
        $cacheKey = "backup-alert-since:{$instance->id}:{$key}";

        if (! $condition['active']) {
            Cache::forget($cacheKey);

            return false;
        }

        $since = $condition['since'] ?? null;

        if ($condition['grace'] > 0) {
            $first = (int) Cache::get($cacheKey, 0);

            if ($first === 0) {
                $first = Carbon::now()->getTimestamp();
                Cache::put($cacheKey, $first, 86400 * 7);
            }

            if (Carbon::now()->getTimestamp() - $first < $condition['grace']) {
                return false;
            }

            $since = Carbon::createFromTimestamp($first);
        }

        Cache::forget($cacheKey);

        BackupAlert::create([
            'app_instance_id' => $instance->id,
            'key' => $key,
            'detail' => mb_substr((string) $condition['detail'], 0, 1500),
            'started_at' => $since ?? Carbon::now(),
        ]);
        $instance->unsetRelation('openBackupAlerts');
        $instance->load('openBackupAlerts');

        return true;
    }

    private function resolve(BackupAlert $alert, bool $notify): void
    {
        $now = Carbon::now();
        // `resolved_notified_at` set without a mail means "no recovery mail needed".
        $alert->update(['resolved_at' => $now] + ($notify ? [] : ['resolved_notified_at' => $now]));
    }

    /** Send the start mails and recovery mails that are due. @return int mails sent */
    private function sendDue(): int
    {
        $to = self::recipients();

        if ($to === []) {
            return 0;
        }

        $sent = 0;

        $due = BackupAlert::query()->with('instance')
            ->where(fn ($q) => $q
                ->where(fn ($q) => $q->whereNull('resolved_at')->whereNull('notified_at'))
                ->orWhere(fn ($q) => $q->whereNotNull('resolved_at')->whereNotNull('notified_at')->whereNull('resolved_notified_at')
                    ->where('resolved_at', '>=', now()->subDays(2))))
            ->orderBy('id')
            ->get();

        foreach ($due as $alert) {
            $recovered = $alert->resolved_at !== null;

            try {
                Mail::to($to)->send(new BackupAlertMail($alert, $recovered));
            } catch (Throwable $e) {
                report($e);

                continue; // stays due: tried again at the next run, never twice once it succeeded

            }

            $alert->update($recovered ? ['resolved_notified_at' => now()] : ['notified_at' => now()]);
            $sent++;
        }

        return $sent;
    }

    private static function verifyDetail(BackupVerification $check): string
    {
        if ($check->status === BackupVerification::ERROR) {
            return 'تعذّر فحص مطابقة قاعدة البيانات: '.mb_substr((string) $check->error, 0, 400);
        }

        $tables = array_map(fn (array $d) => (string) $d['table'], $check->differing ?? []);
        $shown = implode('، ', array_slice($tables, 0, 10));

        return 'اختلفت بيانات قاعدة الظل عن المتجر في '.count($tables).' جدول: '.$shown.(count($tables) > 10 ? ' …' : '');
    }

    public static function cairo(Carbon $time): string
    {
        return $time->clone()->setTimezone('Africa/Cairo')->format('Y-m-d H:i');
    }
}
