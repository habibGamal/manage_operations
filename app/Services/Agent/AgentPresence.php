<?php

namespace App\Services\Agent;

use App\Models\Agent;

class AgentPresence
{
    public function __construct(private AgentBroadcaster $broadcaster) {}

    /**
     * Store a heartbeat payload and broadcast the new status.
     *
     * @param  array<string, mixed>  $payload
     */
    public function heartbeat(Agent $agent, array $payload): void
    {
        $agent->update([
            'agent_version' => $payload['agent_version'] ?? $agent->agent_version,
            'last_heartbeat_at' => now(),
            'last_status' => $payload,
            'presence_online' => true,
        ]);

        $agent->instance()->update(['last_ping_at' => now()]);

        $this->broadcaster->agentStatus($agent);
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
                $count++;
            });

        return $count;
    }
}
