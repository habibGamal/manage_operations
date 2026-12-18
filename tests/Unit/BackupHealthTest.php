<?php

use App\Services\Backup\BackupHealth;
use Illuminate\Support\Carbon;

function bh(array $o = []): array
{
    $now = Carbon::parse('2026-12-18 12:00:00', 'UTC');

    return BackupHealth::classify(
        enabled: $o['enabled'] ?? true,
        state: array_key_exists('state', $o) ? $o['state'] : 'active',
        lastPieceAt: array_key_exists('piece', $o) ? $o['piece'] : $now->copy()->subMinutes(3),
        enabledAt: array_key_exists('enabledAt', $o) ? $o['enabledAt'] : $now->copy()->subDays(2),
        lastHeartbeatAt: array_key_exists('heartbeat', $o) ? $o['heartbeat'] : $now->copy()->subSeconds(20),
        waitingPieces: $o['waiting'] ?? 0,
        oldestWaitingMinutes: $o['oldest'] ?? 0,
        now: $now,
    );
}

function bhAgo(int $minutes): Carbon
{
    return Carbon::parse('2026-12-18 12:00:00', 'UTC')->subMinutes($minutes);
}

test('disabled is grey whatever else is reported', function () {
    expect(bh(['enabled' => false])['health'])->toBe('grey')
        ->and(bh(['enabled' => false, 'state' => 'error', 'heartbeat' => null])['reason'])->toBe('disabled');
});

test('a fresh piece on an active agent is green', function () {
    expect(bh())->toBe(['health' => 'green', 'reason' => 'ok']);
    expect(bh(['piece' => bhAgo(44)])['health'])->toBe('green');
});

test('a piece 45 minutes to 2 hours old is yellow', function () {
    expect(bh(['piece' => bhAgo(45)]))->toBe(['health' => 'yellow', 'reason' => 'late']);
    expect(bh(['piece' => bhAgo(120)])['health'])->toBe('yellow');
});

test('a piece older than 2 hours is red', function () {
    expect(bh(['piece' => bhAgo(121)]))->toBe(['health' => 'red', 'reason' => 'overdue']);
});

test('needs_restart is yellow however old the last piece is', function () {
    expect(bh(['state' => 'needs_restart', 'piece' => null]))->toBe(['health' => 'yellow', 'reason' => 'needs_restart']);
    expect(bh(['state' => 'needs_restart', 'piece' => bhAgo(500), 'enabledAt' => bhAgo(900)])['health'])->toBe('yellow');
});

test('error and chain_mismatch are red', function () {
    expect(bh(['state' => 'error']))->toBe(['health' => 'red', 'reason' => 'error']);
    expect(bh(['state' => 'chain_mismatch']))->toBe(['health' => 'red', 'reason' => 'chain_mismatch']);
});

test('waiting pieces older than 45 minutes make it yellow', function () {
    expect(bh(['waiting' => 2, 'oldest' => 46]))->toBe(['health' => 'yellow', 'reason' => 'waiting_pieces']);
    expect(bh(['waiting' => 2, 'oldest' => 45])['health'])->toBe('green');
    expect(bh(['waiting' => 0, 'oldest' => 90])['health'])->toBe('green');
});

test('an enabled agent offline for more than 10 minutes is red', function () {
    expect(bh(['heartbeat' => bhAgo(11)]))->toBe(['health' => 'red', 'reason' => 'agent_offline']);
    expect(bh(['heartbeat' => null])['health'])->toBe('red');
    expect(bh(['heartbeat' => bhAgo(10)])['health'])->toBe('green');
});

test('no piece yet right after enabling is yellow, and red after 2 hours', function () {
    expect(bh(['piece' => null, 'enabledAt' => bhAgo(5)]))->toBe(['health' => 'yellow', 'reason' => 'waiting_first_piece']);
    expect(bh(['piece' => null, 'enabledAt' => bhAgo(121)])['health'])->toBe('red');
});

test('an agent that has not reported or has not applied the command is yellow', function () {
    expect(bh(['state' => null])['reason'])->toBe('no_report');
    expect(bh(['state' => 'off']))->toBe(['health' => 'yellow', 'reason' => 'not_applied']);
});

it('stretches the thresholds for a 60-minute interval', function () {
    $now = \Carbon\Carbon::parse('2026-12-18 12:00:00');
    $at = fn (int $min) => $now->copy()->subMinutes($min);

    $green = \App\Services\Backup\BackupHealth::classify(true, 'active', $at(55), $at(500), $at(1), now: $now, intervalMinutes: 60);
    $yellow = \App\Services\Backup\BackupHealth::classify(true, 'active', $at(80), $at(500), $at(1), now: $now, intervalMinutes: 60);
    $red = \App\Services\Backup\BackupHealth::classify(true, 'active', $at(160), $at(500), $at(1), now: $now, intervalMinutes: 60);

    expect($green['health'])->toBe('green')
        ->and($yellow['health'])->toBe('yellow')
        ->and($red['health'])->toBe('red');
});
