<?php

use Illuminate\Foundation\Inspiring;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Schedule;

Artisan::command('inspire', function () {
    $this->comment(Inspiring::quote());
})->purpose('Display an inspiring quote');

// Expire/requeue agent commands and announce agents that stopped sending heartbeats.
Schedule::call(function () {
    app(\App\Services\Agent\CommandQueue::class)->sweepInstance();
    app(\App\Services\Agent\CommandQueue::class)->failStaleRunning();
    app(\App\Services\Agent\AgentPresence::class)->announceOffline();
    app(\App\Services\Backup\BackupStatus::class)->refreshHealth();
})->name('agent-maintenance')->everyMinute()->withoutOverlapping();

// Backup retention (agent-protocol 8.6): old copies, pieces nobody needs, stale uploads, restore files.
Schedule::command('backup:prune')->dailyAt('04:30')->withoutOverlapping();
