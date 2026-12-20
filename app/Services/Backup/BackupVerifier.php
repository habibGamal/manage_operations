<?php

namespace App\Services\Backup;

use App\Jobs\ShadowApply;
use App\Models\AgentCommand;
use App\Models\AppInstance;
use App\Models\BackupSetting;
use App\Models\BackupVerification;
use Illuminate\Support\Carbon;
use Throwable;

/**
 * The nightly check (agent-protocol 9.1): issuing `backup.verify`, storing what the shop reports and
 * expiring checks that wait too long. The comparison itself runs inside ShadowDatabase::apply().
 */
class BackupVerifier
{
    public function __construct(
        private BackupManager $manager,
        private BackupStatus $status,
    ) {}

    /** Shops that should be checked tonight: backup active, shadow on and built (or being built). */
    public function eligible(AppInstance $instance): bool
    {
        if (! ShadowDatabase::enabled() || ! $instance->is_active) {
            return false;
        }

        $setting = BackupSetting::query()->where('app_instance_id', $instance->id)->first();
        $report = $instance->agent?->last_status['backup'] ?? null;

        return $setting !== null
            && $setting->enabled
            && is_array($report)
            && ($report['state'] ?? null) === 'active'
            && in_array($setting->shadow_state, [ShadowDatabase::BUILDING, ShadowDatabase::IN_SYNC, ShadowDatabase::BEHIND], true);
    }

    /** `backup:verify`: one command per eligible shop, none while one is still waiting. @return int commands issued */
    public function issueScheduled(): int
    {
        $issued = 0;

        AppInstance::query()->with(['agent', 'backupSetting'])->where('is_active', true)->orderBy('id')->get()
            ->each(function (AppInstance $instance) use (&$issued) {
                if (! $this->eligible($instance)) {
                    return;
                }

                $existing = $instance->commands()
                    ->where('type', AgentCommand::TYPE_BACKUP_VERIFY)
                    ->whereIn('status', ['queued', 'delivered', 'running'])
                    ->where('expires_at', '>', now())
                    ->exists();

                if ($existing) {
                    return;
                }

                $this->manager->verify($instance);
                $issued++;
            });

        return $issued;
    }

    /**
     * Store the `finished.data.verify` object of a succeeded `backup.verify` command. Safe to call twice.
     *
     * @param  array<string, mixed>  $verify
     */
    public function record(AgentCommand $command, array $verify): ?BackupVerification
    {
        if ($command->type !== AgentCommand::TYPE_BACKUP_VERIFY) {
            return null;
        }

        $existing = BackupVerification::query()->where('command_id', $command->id)->first();

        if ($existing !== null) {
            return $existing;
        }

        $file = (string) ($verify['snapshot_file'] ?? '');
        $tables = [];

        foreach ((array) ($verify['tables'] ?? []) as $name => $info) {
            if (is_string($name) && is_array($info) && isset($info['rows'], $info['crc'])) {
                $tables[$name] = ['rows' => (int) $info['rows'], 'crc' => (int) $info['crc']];
            }
        }

        $instance = $command->instance;
        $setting = BackupSetting::query()->where('app_instance_id', $instance->id)->first();

        try {
            $takenAt = isset($verify['taken_at']) ? Carbon::parse((string) $verify['taken_at']) : null;
        } catch (Throwable) {
            $takenAt = null;
        }

        $values = [
            'app_instance_id' => $instance->id,
            'command_id' => $command->id,
            'epoch' => $setting?->epoch,
            'snapshot_file' => mb_substr($file, 0, 128),
            'taken_at' => $takenAt,
            'duration_ms' => max(0, (int) ($verify['duration_ms'] ?? 0)),
            'shop_result' => $tables,
            'status' => BackupVerification::WAITING,
        ];

        $error = null;

        if (preg_match('/^[A-Za-z0-9._-]{1,128}$/', $file) !== 1 || $tables === []) {
            $error = 'نتيجة الفحص القادمة من المتجر غير مكتملة';
        } elseif (! ShadowDatabase::enabled()) {
            $error = 'قاعدة الظل غير مفعّلة على الخادم';
        } elseif ($setting?->shadow_state === ShadowDatabase::ERROR) {
            $error = 'قاعدة الظل في حالة خطأ: '.($setting->shadow_error ?? '');
        } elseif ($setting === null || $setting->epoch === null) {
            $error = 'لا توجد حقبة نسخ احتياطي لهذا المتجر';
        }

        if ($error !== null) {
            $values['status'] = BackupVerification::ERROR;
            $values['error'] = mb_substr($error, 0, 1500);
            $values['checked_at'] = now();
        }

        $verification = BackupVerification::create($values);

        if ($error === null) {
            ShadowApply::dispatch($instance->id); // runs the comparison as soon as the shadow is at the snapshot
        }

        $this->status->publish($instance);

        return $verification;
    }

    /** A check still waiting after 24 hours becomes an error. @return int rows changed */
    public function expireStale(?AppInstance $instance = null): int
    {
        $stale = BackupVerification::query()
            ->where('status', BackupVerification::WAITING)
            ->where('created_at', '<=', now()->subHours(BackupVerification::WAIT_LIMIT_HOURS))
            ->when($instance, fn ($q) => $q->where('app_instance_id', $instance->id))
            ->get();

        foreach ($stale as $verification) {
            $verification->update([
                'status' => BackupVerification::ERROR,
                'error' => 'انتظر الفحص أكثر من 24 ساعة دون أن تصل قاعدة الظل إلى نقطة المقارنة',
                'checked_at' => now(),
            ]);

            $this->status->publish($verification->instance);
        }

        return $stale->count();
    }

    /** The newest verification (any status), or null. */
    public function latest(AppInstance $instance): ?BackupVerification
    {
        return BackupVerification::query()->where('app_instance_id', $instance->id)->orderByDesc('id')->first();
    }

    /**
     * `last_verify` of `GET /backup/head` (agent-protocol 9.3).
     *
     * @return array{at: ?string, status: string, mismatched_tables: list<string>}|null
     */
    public function lastVerifyForHead(AppInstance $instance): ?array
    {
        $last = $this->latest($instance);

        if ($last === null) {
            return null;
        }

        return [
            'at' => $last->at()?->toIso8601String(),
            'status' => $last->status,
            'mismatched_tables' => array_values(array_map(fn (array $d) => (string) $d['table'], $last->differing ?? [])),
        ];
    }

    /**
     * Last check plus the 14-day history for the backup card.
     *
     * @return array{last: ?array<string, mixed>, history: list<array<string, mixed>>}
     */
    public function cardData(AppInstance $instance): array
    {
        $rows = BackupVerification::query()
            ->where('app_instance_id', $instance->id)
            ->where('created_at', '>=', now()->subDays(14))
            ->orderByDesc('id')
            ->limit(60)
            ->get();

        $last = $this->latest($instance);

        return [
            'last' => $last?->summary(),
            'history' => $rows->map(fn (BackupVerification $v) => $v->summary())->all(),
        ];
    }
}
