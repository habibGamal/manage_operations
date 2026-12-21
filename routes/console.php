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

// Nightly check (agent-protocol 9.1): every shop with an active backup and a shadow database reports table
// fingerprints; the comparison runs in the shadow apply job. The command waits 12 h for shops that are off at night.
Schedule::command('backup:verify')
    ->dailyAt(sprintf('%02d:00', max(0, min(23, (int) config('agent.backup.verify_hour', 2)))))
    ->timezone('Africa/Cairo')
    ->withoutOverlapping();

// Backup alerts and their e-mails (agent-protocol 9.4).
Schedule::command('backup:alerts')->everyFiveMinutes()->withoutOverlapping();
