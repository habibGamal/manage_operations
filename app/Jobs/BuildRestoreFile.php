<?php

namespace App\Jobs;

use App\Models\BackupRestore;
use App\Services\Backup\RestoreBuilder;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Throwable;

/** Build the restore file of one backup_restores row (agent-protocol 8.8). */
class BuildRestoreFile implements ShouldQueue
{
    use Queueable;

    public int $tries = 1;

    public int $timeout = 14400;

    public function __construct(public string $restoreId)
    {
        $this->onQueue('backup');
    }

    public function handle(RestoreBuilder $builder): void
    {
        $restore = BackupRestore::query()->find($this->restoreId);

        if ($restore === null || $restore->status !== BackupRestore::BUILDING) {
            return;
        }

        $builder->build($restore);
    }

    public function failed(Throwable $e): void
    {
        BackupRestore::query()->whereKey($this->restoreId)->where('status', BackupRestore::BUILDING)
            ->update(['status' => BackupRestore::FAILED, 'error' => mb_substr($e->getMessage(), 0, 1500)]);
    }
}
