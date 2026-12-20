<?php

namespace App\Services\Backup;

use App\Models\Agent;
use App\Models\AppInstance;
use App\Models\BackupAlert;
use App\Models\BackupFull;
use App\Models\BackupPiece;
use App\Models\BackupRestore;
use App\Models\BackupSetting;
use App\Services\Agent\AgentBroadcaster;
use Illuminate\Support\Carbon;

/**
 * Builds the backup summary shown in the UI and broadcast as BackupStatusUpdated.
 */
class BackupStatus
{
    /** Rows of the full copies / restores lists sent to the page. */
    private const LIST_LIMIT = 20;

    public function __construct(private AgentBroadcaster $broadcaster) {}

    /**
     * Keep only the documented keys of the heartbeat `backup` object (protocol 7.8).
     *
     * @param  array<string, mixed>  $raw
     * @return array<string, mixed>
     */
    public static function normalize(array $raw): array
    {
        $upload = $raw['current_upload'] ?? null;
        $lastFull = $raw['last_full'] ?? null;
        $fullUpload = $raw['full_upload'] ?? null;

        return [
            'enabled' => (bool) ($raw['enabled'] ?? false),
            'state' => isset($raw['state']) ? mb_substr((string) $raw['state'], 0, 32) : null,
            'epoch' => isset($raw['epoch']) ? mb_substr((string) $raw['epoch'], 0, 64) : null,
            'interval_minutes' => isset($raw['interval_minutes']) ? (int) $raw['interval_minutes'] : null,
            'last_confirmed_seq' => isset($raw['last_confirmed_seq']) ? (int) $raw['last_confirmed_seq'] : null,
            'last_confirmed_at' => isset($raw['last_confirmed_at']) ? (string) $raw['last_confirmed_at'] : null,
            'waiting_pieces' => (int) ($raw['waiting_pieces'] ?? 0),
            'oldest_waiting_minutes' => (int) ($raw['oldest_waiting_minutes'] ?? 0),
            'current_upload' => is_array($upload) ? [
                'seq' => (int) ($upload['seq'] ?? 0),
                'percent' => max(0, min(100, (int) ($upload['percent'] ?? 0))),
                'kbps' => max(0, (int) ($upload['kbps'] ?? 0)),
            ] : null,
            'binlog_file' => isset($raw['binlog_file']) ? mb_substr((string) $raw['binlog_file'], 0, 128) : null,
            'binlog_disk_mb' => isset($raw['binlog_disk_mb']) ? (int) $raw['binlog_disk_mb'] : null,
            'last_error' => isset($raw['last_error']) && $raw['last_error'] !== '' ? mb_substr((string) $raw['last_error'], 0, 500) : null,
            // protocol 8.5
            'db_name' => isset($raw['db_name']) && $raw['db_name'] !== '' ? mb_substr((string) $raw['db_name'], 0, 64) : null,
            'last_full' => is_array($lastFull) ? [
                'kind' => mb_substr((string) ($lastFull['kind'] ?? ''), 0, 8),
                'id' => mb_substr((string) ($lastFull['id'] ?? ''), 0, 64),
                'made_at' => isset($lastFull['made_at']) ? (string) $lastFull['made_at'] : null,
                'size' => (int) ($lastFull['size'] ?? 0),
            ] : null,
            'next_full_at' => isset($raw['next_full_at']) && $raw['next_full_at'] !== '' ? mb_substr((string) $raw['next_full_at'], 0, 40) : null,
            'full_upload' => is_array($fullUpload) ? [
                'kind' => mb_substr((string) ($fullUpload['kind'] ?? ''), 0, 8),
                'id' => mb_substr((string) ($fullUpload['id'] ?? ''), 0, 64),
                'chunk' => max(0, (int) ($fullUpload['chunk'] ?? 0)),
                'chunks' => max(0, (int) ($fullUpload['chunks'] ?? 0)),
                'percent' => max(0, min(100, (int) ($fullUpload['percent'] ?? 0))),
                'kbps' => max(0, (int) ($fullUpload['kbps'] ?? 0)),
            ] : null,
        ];
    }

    /**
     * The newest piece of the instance's current epoch, or null.
     */
    public function latestPiece(AppInstance $instance): ?BackupPiece
    {
        $epoch = $instance->backupSetting?->epoch ?? BackupSetting::query()->where('app_instance_id', $instance->id)->value('epoch');

        if ($epoch === null) {
            return null;
        }

        return BackupPiece::query()
            ->where('app_instance_id', $instance->id)
            ->where('epoch', $epoch)
            ->orderByDesc('seq')
            ->first();
    }

    /**
     * @param  ?BackupPiece  $latest  newest stored piece (ignored when $latestLoaded is false: it is queried)
     * @param  bool  $detail  include the full copies, shadow and restore lists (skipped for the shops table)
     * @return array<string, mixed>
     */
    public function summary(AppInstance $instance, ?BackupPiece $latest = null, bool $latestLoaded = false, bool $detail = true): array
    {
        $instance->loadMissing(['backupSetting', 'agent', 'openBackupAlerts']);

        /** @var ?BackupSetting $setting */
        $setting = $instance->backupSetting;
        /** @var ?Agent $agent */
        $agent = $instance->agent;

        if (! $latestLoaded) {
            $latest = $this->latestPiece($instance);
        } elseif ($latest !== null && $latest->epoch !== $setting?->epoch) {
            // A piece of an older epoch: the current epoch has none yet.
            $latest = null;
        }

        $report = isset($agent?->last_status['backup']) && is_array($agent->last_status['backup'])
            ? self::normalize($agent->last_status['backup'])
            : null;

        $enabled = (bool) $setting?->enabled;

        $verdict = BackupHealth::classify(
            enabled: $enabled,
            state: $report['state'] ?? null,
            lastPieceAt: $latest?->received_at,
            enabledAt: $setting?->enabled_at,
            lastHeartbeatAt: $agent?->last_heartbeat_at,
            waitingPieces: $report['waiting_pieces'] ?? 0,
            oldestWaitingMinutes: $report['oldest_waiting_minutes'] ?? 0,
            intervalMinutes: (int) ($setting?->interval_minutes ?? 30),
        );

        return [
            'instance_id' => $instance->id,
            'health' => $verdict['health'],
            'reason' => $verdict['reason'],
            'enabled' => $enabled,
            'interval_minutes' => $setting?->interval_minutes ?? BackupSetting::DEFAULT_INTERVAL,
            'epoch' => $setting?->epoch,
            'agent_online' => (bool) $agent?->isOnline(),
            'has_agent' => $agent !== null,
            'state' => $report['state'] ?? null,
            'last_seq' => $latest?->seq ?? 0,
            'last_piece_at' => $latest?->received_at?->toIso8601String(),
            'last_confirmed_seq' => $report['last_confirmed_seq'] ?? null,
            'last_confirmed_at' => $report['last_confirmed_at'] ?? null,
            'waiting_pieces' => $report['waiting_pieces'] ?? 0,
            'oldest_waiting_minutes' => $report['oldest_waiting_minutes'] ?? 0,
            'current_upload' => $report['current_upload'] ?? null,
            'binlog_file' => $report['binlog_file'] ?? null,
            'binlog_disk_mb' => $report['binlog_disk_mb'] ?? null,
            'last_error' => $report['last_error'] ?? null,
            'latest_piece' => $latest?->summary(),
            'full_every_days' => $setting?->full_every_days ?? BackupSetting::DEFAULT_FULL_EVERY_DAYS,
            'full_hour' => $setting?->full_hour ?? BackupSetting::DEFAULT_FULL_HOUR,
            'db_name' => $report['db_name'] ?? null,
            'last_full' => $report['last_full'] ?? null,
            'next_full_at' => $report['next_full_at'] ?? null,
            'full_upload' => $report['full_upload'] ?? null,
            // protocol 9.4: problems that started and were not resolved yet
            'alerts' => $instance->openBackupAlerts->map(fn (BackupAlert $a) => $a->summary())->values()->all(),
        ] + ($detail ? $this->detail($instance, $setting) : $this->emptyDetail());
    }

    /** @return array<string, mixed> */
    private function emptyDetail(): array
    {
        return ['fulls' => [], 'restores' => [], 'restore_window' => null, 'shadow' => null, 'verify' => null];
    }

    /**
     * Full copies, restores and shadow state (agent-protocol 8).
     *
     * @return array<string, mixed>
     */
    private function detail(AppInstance $instance, ?BackupSetting $setting): array
    {
        $shadow = app(ShadowDatabase::class);
        $verify = app(BackupVerifier::class)->cardData($instance);

        if ($setting === null) {
            return ['fulls' => [], 'restores' => [], 'restore_window' => null, 'shadow' => $shadow->summary($instance, null), 'verify' => $verify];
        }

        $oldest = BackupFull::query()
            ->where('app_instance_id', $instance->id)->where('kind', BackupFull::KIND_DB)->where('status', BackupFull::COMPLETE)
            ->min('made_at');

        return [
            'fulls' => BackupFull::query()
                ->where('app_instance_id', $instance->id)
                ->orderByDesc('made_at')
                ->limit(self::LIST_LIMIT)
                ->get()
                ->map(fn (BackupFull $f) => $f->summary())
                ->all(),
            'restores' => BackupRestore::query()
                ->with('creator')
                ->where('app_instance_id', $instance->id)
                ->orderByDesc('created_at')
                ->limit(10)
                ->get()
                ->map(fn (BackupRestore $r) => $r->summary())
                ->all(),
            'restore_window' => $oldest === null ? null : [
                'from' => Carbon::parse($oldest, 'UTC')->toIso8601String(),
            ],
            'shadow' => $shadow->summary($instance, $setting),
            'verify' => $verify,
        ];
    }

    /**
     * Broadcast the current summary and remember its health.
     *
     * @return array<string, mixed> the summary that was broadcast
     */
    public function publish(AppInstance $instance): array
    {
        $summary = $this->summary($instance->refresh());

        $this->announce($instance, $summary);

        return $summary;
    }

    /**
     * Remember the health of an already built summary and broadcast it.
     *
     * @param  array<string, mixed>  $summary
     */
    public function announce(AppInstance $instance, array $summary): void
    {
        $this->rememberHealth($instance, (string) $summary['health']);
        $this->broadcaster->backupStatus($instance->id, $summary);
    }

    /** Broadcast the instance's backup status when backup is switched on (used when its agent goes offline). */
    public function publishIfEnabled(AppInstance $instance): void
    {
        if (BackupSetting::query()->where('app_instance_id', $instance->id)->where('enabled', true)->exists()) {
            $this->publish($instance);
        }
    }

    /**
     * Recompute the light of every enabled backup and broadcast the ones that changed
     * (a green light turns yellow and red just by time passing).
     */
    public function refreshHealth(): int
    {
        $changed = 0;

        BackupSetting::query()
            ->where('enabled', true)
            ->with('instance.agent')
            ->get()
            ->each(function (BackupSetting $setting) use (&$changed) {
                $instance = $setting->instance;
                $summary = $this->summary($instance);

                if ($summary['health'] !== $setting->health) {
                    $this->announce($instance, $summary);
                    $changed++;
                }
            });

        return $changed;
    }

    public function rememberHealth(AppInstance $instance, string $health): void
    {
        BackupSetting::query()
            ->where('app_instance_id', $instance->id)
            ->where(fn ($q) => $q->whereNull('health')->orWhere('health', '!=', $health))
            ->update(['health' => $health, 'updated_at' => Carbon::now()]);
    }

    /** Stored (last broadcast) health, grey when the instance never enabled backup. */
    public function storedHealth(AppInstance $instance): string
    {
        return BackupSetting::query()->where('app_instance_id', $instance->id)->value('health') ?? BackupHealth::GREY;
    }
}
