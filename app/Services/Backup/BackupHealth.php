<?php

namespace App\Services\Backup;

use Carbon\CarbonInterface;
use Illuminate\Support\Carbon;

/**
 * Server-side backup health (agent-protocol 7, green / yellow / red / grey).
 *
 * Pure: everything it needs is passed in, so it is unit tested without a database.
 */
class BackupHealth
{
    public const GREEN = 'green';

    public const YELLOW = 'yellow';

    public const RED = 'red';

    public const GREY = 'grey';

    /** A piece younger than this is fresh. */
    public const FRESH_SECONDS = 45 * 60;

    /** A piece older than this is overdue (red). */
    public const OVERDUE_SECONDS = 2 * 60 * 60;

    /** An enabled agent silent for longer than this is red. */
    public const OFFLINE_SECONDS = 10 * 60;

    /** Waiting pieces older than this make the light yellow. */
    public const WAITING_SECONDS = 45 * 60;

    /** Seconds without a piece after which the light is red (also the `behind` alert threshold). */
    public static function overdueSeconds(int $intervalMinutes): int
    {
        return max(self::OVERDUE_SECONDS, ($intervalMinutes * 2 + 30) * 60);
    }

    /**
     * @param  bool  $enabled  the server's wish (backup_settings.enabled)
     * @param  ?string  $state  agent-reported: off|needs_restart|active|error|chain_mismatch, null when it never reported
     * @param  ?CarbonInterface  $lastPieceAt  when the last piece of the current epoch was stored
     * @param  ?CarbonInterface  $enabledAt  when backup was switched on
     * @param  ?CarbonInterface  $lastHeartbeatAt  last agent heartbeat
     * @return array{health: string, reason: string}
     */
    public static function classify(
        bool $enabled,
        ?string $state,
        ?CarbonInterface $lastPieceAt,
        ?CarbonInterface $enabledAt,
        ?CarbonInterface $lastHeartbeatAt,
        int $waitingPieces = 0,
        int $oldestWaitingMinutes = 0,
        ?CarbonInterface $now = null,
        int $intervalMinutes = 30,
    ): array {
        $now ??= Carbon::now();
        // Longer intervals stretch the thresholds so a 60-minute schedule is not yellow every hour.
        $fresh = max(self::FRESH_SECONDS, ($intervalMinutes + 15) * 60);
        $overdue = self::overdueSeconds($intervalMinutes);

        if (! $enabled) {
            return self::result(self::GREY, 'disabled');
        }

        if ($lastHeartbeatAt === null || $now->getTimestamp() - $lastHeartbeatAt->getTimestamp() > self::OFFLINE_SECONDS) {
            return self::result(self::RED, 'agent_offline');
        }

        if ($state === 'error' || $state === 'chain_mismatch') {
            return self::result(self::RED, $state);
        }

        if ($state === 'needs_restart') {
            return self::result(self::YELLOW, 'needs_restart');
        }

        if ($state === null) {
            return self::result(self::YELLOW, 'no_report');
        }

        if ($state !== 'active') {
            // The agent has not applied the enable command yet.
            return self::result(self::YELLOW, 'not_applied');
        }

        if ($lastPieceAt === null) {
            if ($enabledAt !== null && $now->getTimestamp() - $enabledAt->getTimestamp() > $overdue) {
                return self::result(self::RED, 'overdue');
            }

            return self::result(self::YELLOW, 'waiting_first_piece');
        }

        $age = $now->getTimestamp() - $lastPieceAt->getTimestamp();

        if ($age > $overdue) {
            return self::result(self::RED, 'overdue');
        }

        if ($age >= $fresh) {
            return self::result(self::YELLOW, 'late');
        }

        if ($waitingPieces > 0 && $oldestWaitingMinutes * 60 > $fresh) {
            return self::result(self::YELLOW, 'waiting_pieces');
        }

        return self::result(self::GREEN, 'ok');
    }

    /** @return array{health: string, reason: string} */
    private static function result(string $health, string $reason): array
    {
        return ['health' => $health, 'reason' => $reason];
    }
}
