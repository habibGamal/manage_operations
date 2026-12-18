<?php

namespace App\Services\Agent;

use App\Events\AgentStatusUpdated;
use App\Events\BackupStatusUpdated;
use App\Events\CommandEventsAppended;
use App\Events\CommandStatusChanged;
use App\Models\Agent;
use App\Models\AgentCommand;
use Throwable;

/**
 * Broadcasting must never break the agent API: if Reverb is down we log and carry on.
 */
class AgentBroadcaster
{
    /** Pusher protocol messages are limited to ~10 KB; stay well below. */
    private const MAX_CHUNK_BYTES = 6500;

    public function agentStatus(Agent $agent): void
    {
        $this->safely(fn () => AgentStatusUpdated::dispatch($agent, $agent->app_instance_id));
    }

    /** @param array<string, mixed> $summary */
    public function backupStatus(int $instanceId, array $summary): void
    {
        $this->safely(fn () => BackupStatusUpdated::dispatch($instanceId, $summary));
    }

    public function commandStatus(AgentCommand $command): void
    {
        $this->safely(fn () => CommandStatusChanged::dispatch($command));
    }

    /**
     * @param  list<array{seq:int,type:string,data:array<string,mixed>,at:string}>  $events
     */
    public function commandEvents(AgentCommand $command, array $events): void
    {
        if ($events === []) {
            return;
        }

        $chunk = [];
        $size = 0;

        foreach ($events as $event) {
            $eventSize = strlen((string) json_encode($event));

            if ($chunk !== [] && $size + $eventSize > self::MAX_CHUNK_BYTES) {
                $this->sendChunk($command, $chunk);
                $chunk = [];
                $size = 0;
            }

            $chunk[] = $event;
            $size += $eventSize;
        }

        $this->sendChunk($command, $chunk);
    }

    /** @param list<array{seq:int,type:string,data:array<string,mixed>,at:string}> $chunk */
    private function sendChunk(AgentCommand $command, array $chunk): void
    {
        $last = (int) end($chunk)['seq'];

        $this->safely(fn () => CommandEventsAppended::dispatch(
            $command->id,
            $command->app_instance_id,
            $chunk,
            $last,
        ));
    }

    private function safely(callable $callback): void
    {
        try {
            $callback();
        } catch (Throwable $e) {
            report($e);
        }
    }
}
