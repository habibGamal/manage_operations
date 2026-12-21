<?php

namespace App\Services\Agent;

use App\Enums\CommandStatus;
use App\Models\AgentCommand;
use App\Models\AppInstance;
use App\Models\User;

class CommandDispatcher
{
    public function __construct(private AgentBroadcaster $broadcaster) {}

    /**
     * Queue a command for the instance's agent.
     *
     * @param  array<string, mixed>  $args
     * @param  ?string  $label  who asked when it was not an operator, e.g. the POS user (agent-protocol 9.3)
     * @param  ?int  $ttlSeconds  how long the command stays valid (default: config agent.command_ttl_seconds)
     */
    public function dispatch(AppInstance $instance, string $type, ?User $by = null, array $args = [], ?string $label = null, ?int $ttlSeconds = null): AgentCommand
    {
        $command = AgentCommand::create([
            'app_instance_id' => $instance->id,
            'type' => $type,
            'args' => $args,
            'status' => CommandStatus::Queued,
            'issued_by' => $by?->id,
            'issued_by_label' => $label,
            'issued_at' => now(),
            'expires_at' => now()->addSeconds($ttlSeconds ?? (int) config('agent.command_ttl_seconds')),
        ]);

        $this->broadcaster->commandStatus($command);

        return $command;
    }

    /**
     * Existing unfinished command of this type (so a double click does not queue two deploys).
     */
    public function activeCommand(AppInstance $instance, string $type): ?AgentCommand
    {
        return $instance->commands()
            ->where('type', $type)
            ->whereIn('status', CommandStatus::activeValues())
            ->where('expires_at', '>', now())
            ->latest('issued_at')
            ->first();
    }
}
