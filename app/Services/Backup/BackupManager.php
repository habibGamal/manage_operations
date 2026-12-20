<?php

namespace App\Services\Backup;

use App\Models\AgentCommand;
use App\Models\AppInstance;
use App\Models\BackupSetting;
use App\Models\User;
use App\Services\Agent\CommandDispatcher;
use Illuminate\Support\Facades\DB;

/**
 * Issues the backup.* commands (agent-protocol 7.1) and mirrors the switch on the server.
 */
class BackupManager
{
    public function __construct(
        private CommandDispatcher $dispatcher,
        private BackupStatus $status,
    ) {}

    /**
     * Switch backup on. The command id becomes the new epoch, set on the server immediately.
     */
    public function enable(AppInstance $instance, int $intervalMinutes, ?User $by = null, ?string $label = null): AgentCommand
    {
        $existing = $this->dispatcher->activeCommand($instance, AgentCommand::TYPE_BACKUP_ENABLE);
        // The shop's existing schedule of full copies is kept (agent-protocol 9.3).
        $current = BackupSetting::query()->where('app_instance_id', $instance->id)->first();
        $fullEveryDays = $current?->full_every_days ?? BackupSetting::DEFAULT_FULL_EVERY_DAYS;
        $fullHour = $current?->full_hour ?? BackupSetting::DEFAULT_FULL_HOUR;

        if ($existing && ($existing->args['interval_minutes'] ?? null) === $intervalMinutes) {
            return $existing;
        }

        $command = DB::transaction(function () use ($instance, $intervalMinutes, $by, $label, $fullEveryDays, $fullHour) {
            $command = $this->dispatcher->dispatch($instance, AgentCommand::TYPE_BACKUP_ENABLE, $by, [
                'interval_minutes' => $intervalMinutes,
                'full_every_days' => $fullEveryDays,
                'full_hour' => $fullHour,
            ], $label);

            BackupSetting::updateOrCreate(
                ['app_instance_id' => $instance->id],
                [
                    'enabled' => true,
                    'interval_minutes' => $intervalMinutes,
                    'full_every_days' => $fullEveryDays,
                    'full_hour' => $fullHour,
                    'epoch' => $command->id,
                    'enabled_at' => now(),
                    'enabled_by' => $by?->id,
                    'health' => null,
                ],
            );

            return $command;
        });

        $this->status->publish($instance);

        return $command;
    }

    public function disable(AppInstance $instance, ?User $by = null, ?string $label = null): AgentCommand
    {
        $command = $this->dispatcher->activeCommand($instance, AgentCommand::TYPE_BACKUP_DISABLE)
            ?? $this->dispatcher->dispatch($instance, AgentCommand::TYPE_BACKUP_DISABLE, $by, [], $label);

        BackupSetting::query()->where('app_instance_id', $instance->id)->update(['enabled' => false]);

        $this->status->publish($instance);

        return $command;
    }

    public function backupNow(AppInstance $instance, ?User $by = null, ?string $label = null): AgentCommand
    {
        return $this->dispatcher->activeCommand($instance, AgentCommand::TYPE_BACKUP_NOW)
            ?? $this->dispatcher->dispatch($instance, AgentCommand::TYPE_BACKUP_NOW, $by, [], $label);
    }

    /**
     * Ask the shop for its table fingerprints (agent-protocol 9.1). Valid for 12 hours because shops
     * are often switched off at night.
     */
    public function verify(AppInstance $instance, ?User $by = null, ?string $label = null): AgentCommand
    {
        return $this->dispatcher->activeCommand($instance, AgentCommand::TYPE_BACKUP_VERIFY)
            ?? $this->dispatcher->dispatch(
                $instance,
                AgentCommand::TYPE_BACKUP_VERIFY,
                $by,
                [],
                $label,
                (int) config('agent.backup.verify_ttl_seconds', 43200),
            );
    }

    /** Make a db and a files full copy now (protocol 8.1). */
    public function fullNow(AppInstance $instance, ?User $by = null): AgentCommand
    {
        return $this->dispatcher->activeCommand($instance, AgentCommand::TYPE_BACKUP_FULL_NOW)
            ?? $this->dispatcher->dispatch($instance, AgentCommand::TYPE_BACKUP_FULL_NOW, $by, ['kinds' => ['db', 'files']]);
    }

    /** Write the MariaDB settings and restart the database now. */
    public function applyConfig(AppInstance $instance, ?User $by = null): AgentCommand
    {
        return $this->dispatcher->activeCommand($instance, AgentCommand::TYPE_BACKUP_APPLY_CONFIG)
            ?? $this->dispatcher->dispatch($instance, AgentCommand::TYPE_BACKUP_APPLY_CONFIG, $by);
    }
}
