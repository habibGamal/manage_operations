<?php

namespace App\Events;

use Illuminate\Broadcasting\InteractsWithSockets;
use Illuminate\Broadcasting\PrivateChannel;
use Illuminate\Contracts\Broadcasting\ShouldBroadcastNow;
use Illuminate\Foundation\Events\Dispatchable;

class CommandEventsAppended implements ShouldBroadcastNow
{
    use Dispatchable, InteractsWithSockets;

    /**
     * @param  list<array{seq:int,type:string,data:array<string,mixed>,at:string}>  $events
     */
    public function __construct(
        public string $commandId,
        public int $instanceId,
        public array $events,
        public int $lastSeq,
    ) {}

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
        return 'CommandEventsAppended';
    }

    /** @return array<string, mixed> */
    public function broadcastWith(): array
    {
        return [
            'command_id' => $this->commandId,
            'instance_id' => $this->instanceId,
            'events' => $this->events,
            'last_seq' => $this->lastSeq,
        ];
    }
}
