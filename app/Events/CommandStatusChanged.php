<?php

namespace App\Events;

use App\Models\AgentCommand;
use Illuminate\Broadcasting\InteractsWithSockets;
use Illuminate\Broadcasting\PrivateChannel;
use Illuminate\Contracts\Broadcasting\ShouldBroadcastNow;
use Illuminate\Foundation\Events\Dispatchable;

class CommandStatusChanged implements ShouldBroadcastNow
{
    use Dispatchable, InteractsWithSockets;

    /** @var array<string, mixed> */
    public array $command;

    public function __construct(AgentCommand $command)
    {
        $command->loadMissing('issuer');
        $this->command = $command->summary();
    }

    /** @return list<PrivateChannel> */
    public function broadcastOn(): array
    {
        return [
            new PrivateChannel('operations'),
            new PrivateChannel("instances.{$this->command['instance_id']}"),
        ];
    }

    public function broadcastAs(): string
    {
        return 'CommandStatusChanged';
    }

    /** @return array<string, mixed> */
    public function broadcastWith(): array
    {
        return ['command' => $this->command];
    }
}
