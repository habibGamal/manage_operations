<?php

namespace App\Events;

use Illuminate\Broadcasting\InteractsWithSockets;
use Illuminate\Broadcasting\PrivateChannel;
use Illuminate\Contracts\Broadcasting\ShouldBroadcastNow;
use Illuminate\Foundation\Events\Dispatchable;

class BackupStatusUpdated implements ShouldBroadcastNow
{
    use Dispatchable, InteractsWithSockets;

    /**
     * @param  array<string, mixed>  $backup  see BackupStatus::summary()
     */
    public function __construct(public int $instanceId, public array $backup) {}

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
        return 'BackupStatusUpdated';
    }

    /** @return array<string, mixed> */
    public function broadcastWith(): array
    {
        return ['instance_id' => $this->instanceId, 'backup' => $this->backup];
    }
}
