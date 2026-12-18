<?php

namespace App\Events;

use App\Models\Agent;
use Illuminate\Broadcasting\InteractsWithSockets;
use Illuminate\Broadcasting\PrivateChannel;
use Illuminate\Contracts\Broadcasting\ShouldBroadcastNow;
use Illuminate\Foundation\Events\Dispatchable;

class AgentStatusUpdated implements ShouldBroadcastNow
{
    use Dispatchable, InteractsWithSockets;

    /** @var array<string, mixed> */
    public array $agent;

    public function __construct(Agent $agent, public int $instanceId)
    {
        $this->agent = $agent->summary();
    }

    /** @return list<PrivateChannel> */
    public function broadcastOn(): array
    {
        return [
            new PrivateChannel('operations'),
            new PrivateChannel("instances.{$this->instanceId}"),
        ];
    }

    public function broadcastAs(): string
    {
        return 'AgentStatusUpdated';
    }

    /** @return array<string, mixed> */
    public function broadcastWith(): array
    {
        return ['instance_id' => $this->instanceId, 'agent' => $this->agent];
    }
}
