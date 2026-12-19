<?php

namespace App\Jobs;

use App\Models\AppInstance;
use App\Services\Backup\ShadowDatabase;
use Illuminate\Contracts\Queue\ShouldBeUniqueUntilProcessing;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Illuminate\Support\Facades\Cache;
use Throwable;

/** Drop and rebuild the shadow database from the newest complete db copy (agent-protocol 8.7). */
class ShadowRebuild implements ShouldBeUniqueUntilProcessing, ShouldQueue
{
    use Queueable;

    public int $timeout = 14400;

    public function __construct(public int $instanceId)
    {
        $this->onQueue('backup');
    }

    public function uniqueId(): string
    {
        return 'shadow-rebuild:'.$this->instanceId;
    }

    public function retryUntil(): \DateTimeInterface
    {
        return now()->addHours(12);
    }

    public function handle(ShadowDatabase $shadow): void
    {
        $instance = AppInstance::query()->find($this->instanceId);

        if ($instance === null || ! ShadowDatabase::enabled()) {
            return;
        }

        $lock = Cache::lock(ShadowDatabase::lockKey($instance->id), 14400);

        if (! $lock->get()) {
            $this->release(30); // another rebuild or apply of this instance is running

            return;
        }

        try {
            $shadow->rebuild($instance);
        } finally {
            $lock->release();
        }
    }

    public function failed(Throwable $e): void
    {
        $instance = AppInstance::query()->find($this->instanceId);

        if ($instance !== null) {
            app(ShadowDatabase::class)->fail($instance, $e->getMessage());
        }
    }
}
