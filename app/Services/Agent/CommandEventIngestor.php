<?php

namespace App\Services\Agent;

use App\Enums\CommandStatus;
use App\Models\AgentCommand;
use App\Models\AgentCommandEvent;
use App\Services\Backup\BackupVerifier;
use App\Services\Backup\RestoreManager;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\DB;

class CommandEventIngestor
{
    public function __construct(private AgentBroadcaster $broadcaster) {}

    /**
     * Store a batch idempotently (per seq) and apply status transitions.
     *
     * @param  list<array{seq:int,type:string,at:string,data?:array<string,mixed>}>  $events
     * @return int highest seq stored for the command
     */
    public function ingest(AgentCommand $command, array $events): int
    {
        usort($events, fn ($a, $b) => $a['seq'] <=> $b['seq']);

        /** @var list<AgentCommandEvent> $stored */
        $stored = [];
        $statusBefore = $command->status;

        $lastSeq = DB::transaction(function () use ($command, $events, &$stored) {
            /** @var AgentCommand $locked */
            $locked = AgentCommand::query()->lockForUpdate()->findOrFail($command->getKey());

            $existing = AgentCommandEvent::query()
                ->where('command_id', $locked->id)
                ->whereIn('seq', array_column($events, 'seq'))
                ->pluck('seq')
                ->all();

            foreach ($events as $event) {
                if (in_array($event['seq'], $existing, true)) {
                    continue;
                }

                $existing[] = $event['seq'];

                $stored[] = AgentCommandEvent::create([
                    'command_id' => $locked->id,
                    'seq' => $event['seq'],
                    'type' => $event['type'],
                    'data' => $event['data'] ?? [],
                    'at' => Carbon::parse($event['at']),
                ]);

                $this->applyTransition($locked, $event);
            }

            $locked->last_seq = max($locked->last_seq, (int) AgentCommandEvent::where('command_id', $locked->id)->max('seq'));
            $locked->save();

            return $locked->last_seq;
        });

        $command->refresh();

        if ($stored !== []) {
            $this->broadcaster->commandEvents($command, array_map(fn ($e) => $e->toPayload(), $stored));
        }

        // The result of a nightly check (agent-protocol 9.1) arrives in `finished.data.verify`.
        if ($command->type === AgentCommand::TYPE_BACKUP_VERIFY && $command->status === CommandStatus::Succeeded) {
            foreach ($stored as $event) {
                $verify = $event->type === 'finished' ? ($event->data['verify'] ?? null) : null;

                if (is_array($verify)) {
                    app(BackupVerifier::class)->record($command, $verify);
                }
            }
        }

        if ($command->status !== $statusBefore) {
            if ($command->status === CommandStatus::Succeeded && $command->type === AgentCommand::TYPE_DEPLOY) {
                $command->instance->updateDeploy();
            }

            if ($command->type === AgentCommand::TYPE_BACKUP_RESTORE && $command->status->isFinal()) {
                app(RestoreManager::class)->commandFinished($command);
            }

            $this->broadcaster->commandStatus($command);
        }

        return $lastSeq;
    }

    /**
     * @param  array{seq:int,type:string,at:string,data?:array<string,mixed>}  $event
     */
    private function applyTransition(AgentCommand $command, array $event): void
    {
        $data = $event['data'] ?? [];

        if ($event['type'] === 'accepted') {
            if (! $command->status->isFinal()) {
                $command->status = CommandStatus::Running;
                $command->started_at ??= Carbon::parse($event['at']);
            }

            return;
        }

        if ($event['type'] !== 'finished' || $command->status === CommandStatus::Succeeded) {
            return;
        }

        $status = CommandStatus::tryFrom((string) ($data['status'] ?? '')) ?? CommandStatus::Failed;

        if (! in_array($status, [CommandStatus::Succeeded, CommandStatus::Failed, CommandStatus::Rejected], true)) {
            $status = CommandStatus::Failed;
        }

        $command->status = $status;
        $command->finished_at = Carbon::parse($event['at']);
        $command->started_at ??= $command->finished_at;
        $command->exit_code = isset($data['exit_code']) ? (int) $data['exit_code'] : null;
        $command->message = ($data['message'] ?? '') !== '' ? (string) $data['message'] : null;
        $command->pos_version_before = $data['pos_version_before'] ?? $command->pos_version_before;
        $command->pos_version_after = $data['pos_version_after'] ?? $command->pos_version_after;
    }
}
