<?php

namespace App\Services\Backup;

use App\Enums\CommandStatus;
use App\Jobs\BuildRestoreFile;
use App\Models\AgentCommand;
use App\Models\AppInstance;
use App\Models\BackupFull;
use App\Models\BackupRestore;
use App\Models\BackupSetting;
use App\Models\User;
use App\Services\Agent\CommandDispatcher;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\DB;

/**
 * Restore requests, the `backup.restore` command and what happens when it finishes (agent-protocol 8.8).
 */
class RestoreManager
{
    public function __construct(
        private CommandDispatcher $dispatcher,
        private BackupStatus $status,
    ) {}

    /** Oldest complete db copy: a restore target cannot be earlier than this. */
    public function oldestFullAt(AppInstance $instance): ?Carbon
    {
        $value = BackupFull::query()
            ->where('app_instance_id', $instance->id)
            ->where('kind', BackupFull::KIND_DB)
            ->where('status', BackupFull::COMPLETE)
            ->min('made_at');

        return $value === null ? null : Carbon::parse($value, 'UTC');
    }

    /**
     * Create the restore row and queue the build job. Null target means the latest state.
     *
     * @throws \InvalidArgumentException with an Arabic message the page shows
     */
    public function request(AppInstance $instance, ?Carbon $target, ?User $by = null): BackupRestore
    {
        $oldest = $this->oldestFullAt($instance);

        if ($oldest === null) {
            throw new \InvalidArgumentException('لا توجد نسخة كاملة لقاعدة البيانات بعد، لذلك لا يمكن بناء ملف استعادة');
        }

        if ($target !== null && $target->lt($oldest)) {
            throw new \InvalidArgumentException('الوقت المطلوب أقدم من أقدم نسخة كاملة محفوظة');
        }

        if ($target !== null && $target->gt(now())) {
            throw new \InvalidArgumentException('الوقت المطلوب في المستقبل');
        }

        $restore = BackupRestore::create([
            'app_instance_id' => $instance->id,
            'target_at' => $target?->clone()->utc(),
            'status' => BackupRestore::BUILDING,
            'created_by' => $by?->id,
        ]);

        BuildRestoreFile::dispatch($restore->id);
        $this->status->publish($instance);

        return $restore;
    }

    /**
     * Issue `backup.restore` for a ready restore file.
     *
     * @throws \InvalidArgumentException
     */
    public function sendToShop(BackupRestore $restore, ?User $by = null): AgentCommand
    {
        $instance = $restore->instance;

        if (! in_array($restore->status, [BackupRestore::READY, BackupRestore::SENT], true) || $restore->path === null) {
            throw new \InvalidArgumentException('ملف الاستعادة غير جاهز بعد');
        }

        $active = $this->dispatcher->activeCommand($instance, AgentCommand::TYPE_BACKUP_RESTORE);

        if ($active !== null) {
            throw new \InvalidArgumentException('يوجد أمر استعادة قيد التنفيذ لهذا المتجر');
        }

        $command = DB::transaction(function () use ($instance, $restore, $by) {
            $command = $this->dispatcher->dispatch($instance, AgentCommand::TYPE_BACKUP_RESTORE, $by, [
                'restore_id' => $restore->id,
                'size' => $restore->size,
                'sha256' => $restore->sha256,
            ]);

            $restore->forceFill(['status' => BackupRestore::SENT, 'command_id' => $command->id])->save();

            return $command;
        });

        $this->status->publish($instance);

        return $command;
    }

    /**
     * Called when a backup.restore command reaches a final status.
     * Success: the agent started a new epoch (= the command id), so the server follows it.
     */
    public function commandFinished(AgentCommand $command): void
    {
        $restore = BackupRestore::query()->where('command_id', $command->id)->first();

        if ($restore === null) {
            return;
        }

        if ($command->status === CommandStatus::Succeeded) {
            BackupSetting::query()->where('app_instance_id', $command->app_instance_id)->update([
                'epoch' => $command->id,
                'health' => null,
                'updated_at' => now(),
            ]);

            $restore->forceFill(['status' => BackupRestore::RESTORED, 'restored_at' => $command->finished_at ?? now()])->save();
        } elseif ($restore->status === BackupRestore::SENT) {
            // failed / rejected / expired: the file is still good, it can be sent again.
            $restore->forceFill(['status' => BackupRestore::READY, 'error' => $command->message ? mb_substr($command->message, 0, 1500) : null])->save();
        }

        $this->status->publish($command->instance);
    }
}
