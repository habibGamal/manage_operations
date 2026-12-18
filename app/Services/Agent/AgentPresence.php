<?php

namespace App\Services\Agent;

use App\Models\Agent;
use App\Services\Backup\BackupHealth;
use App\Services\Backup\BackupStatus;

class AgentPresence
{
    public function __construct(
        private AgentBroadcaster $broadcaster,
        private BackupStatus $backups,
    ) {}

    /**
     * Store a heartbeat payload and broadcast the new status.
     *
     * @param  array<string, mixed>  $payload
     */
    public function heartbeat(Agent $agent, array $payload): void
    {
        $backupBefore = $agent->last_status['backup'] ?? null;
        $healthBefore = $this->backups->storedHealth($agent->instance);

        if (isset($payload['backup']) && is_array($payload['backup'])) {
            $payload['backup'] = BackupStatus::normalize($payload['backup']);
        }

        $agent->update([
            'agent_version' => $payload['agent_version'] ?? $agent->agent_version,
            'last_heartbeat_at' => now(),
            'last_status' => $payload,
            'presence_online' => true,
        ]);

        $agent->instance()->update(['last_ping_at' => now()]);

        $this->broadcaster->agentStatus($agent);

        $this->announceBackupChange($agent, $backupBefore, $healthBefore);
    }

    /**
     * Fire BackupStatusUpdated when the reported backup object or the derived light changed.
     *
     * @param  array<string, mixed>|null  $backupBefore
     */
    private function announceBackupChange(Agent $agent, ?array $backupBefore, string $healthBefore): void
    {
        $instance = $agent->instance->refresh();
        $summary = $this->backups->summary($instance);

        $changed = ($agent->last_status['backup'] ?? null) !== $backupBefore || $summary['health'] !== $healthBefore;
        $quiet = $summary['health'] === BackupHealth::GREY && $healthBefore === BackupHealth::GREY;

        if ($changed && ! $quiet) {
            $this->backups->announce($instance, $summary);
        }
    }

    /**
     * Broadcast agents that went silent. Returns how many were announced offline.
     */
    public function announceOffline(): int
    {
        $count = 0;

        Agent::query()
            ->where('presence_online', true)
            ->where(function ($q) {
                $q->whereNull('last_heartbeat_at')
                    ->orWhere('last_heartbeat_at', '<=', now()->subSeconds(Agent::ONLINE_SECONDS));
            })
            ->get()
            ->each(function (Agent $agent) use (&$count) {
                $agent->update(['presence_online' => false]);
                $this->broadcaster->agentStatus($agent);
                $this->backups->publishIfEnabled($agent->instance);
                $count++;
            });

        return $count;
    }
}
