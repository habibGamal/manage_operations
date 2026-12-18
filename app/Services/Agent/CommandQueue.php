<?php

namespace App\Services\Agent;

use App\Enums\CommandStatus;
use App\Models\Agent;
use App\Models\AgentCommand;
use Illuminate\Support\Facades\DB;

class CommandQueue
{
    public function __construct(
        private CommandSigner $signer,
        private AgentBroadcaster $broadcaster,
    ) {}

    /**
     * Hand the oldest valid queued command to the agent (marking it delivered), or null.
     *
     * @return array{payload: string, signature: string}|null
     */
    public function next(Agent $agent): ?array
    {
        $this->sweepInstance($agent->app_instance_id);

        $command = DB::transaction(function () use ($agent) {
            $command = AgentCommand::query()
                ->where('app_instance_id', $agent->app_instance_id)
                ->where('status', CommandStatus::Queued->value)
                ->where('expires_at', '>', now())
                ->orderBy('issued_at')
                ->orderBy('created_at')
                ->lockForUpdate()
                ->first();

            $command?->update([
                'status' => CommandStatus::Delivered,
                'delivered_at' => now(),
            ]);

            return $command;
        });

        if (! $command) {
            return null;
        }

        $this->broadcaster->commandStatus($command);

        return $this->signer->envelope($command->load('instance'));
    }

    /**
     * Requeue lost deliveries and expire old queued commands for one instance (or all when null).
     */
    public function sweepInstance(?int $instanceId = null): void
    {
        $scope = fn () => AgentCommand::query()
            ->when($instanceId, fn ($q) => $q->where('app_instance_id', $instanceId));

        // Delivered but never accepted: the response was probably lost.
        $scope()
            ->where('status', CommandStatus::Delivered->value)
            ->where('delivered_at', '<=', now()->subSeconds((int) config('agent.redeliver_after_seconds')))
            ->update(['status' => CommandStatus::Queued->value, 'delivered_at' => null]);

        // Queued past their expiry.
        $scope()
            ->where('status', CommandStatus::Queued->value)
            ->where('expires_at', '<=', now())
            ->get()
            ->each(function (AgentCommand $command) {
                $command->update(['status' => CommandStatus::Expired, 'finished_at' => now()]);
                $this->broadcaster->commandStatus($command);
            });
    }

    /**
     * Fail running commands that went silent for longer than any deploy can take.
     */
    public function failStaleRunning(): void
    {
        AgentCommand::query()
            ->where('status', CommandStatus::Running->value)
            ->where('updated_at', '<=', now()->subSeconds((int) config('agent.running_stale_seconds')))
            ->get()
            ->each(function (AgentCommand $command) {
                $command->update([
                    'status' => CommandStatus::Failed,
                    'finished_at' => now(),
                    'message' => 'انقطعت أخبار التنفيذ من المتجر لفترة طويلة',
                ]);
                $this->broadcaster->commandStatus($command);
            });
    }
}
