<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

/**
 * One nightly (or manual) comparison of a shop with its shadow database (agent-protocol 9.1).
 */
class BackupVerification extends Model
{
    public const WAITING = 'waiting_shadow';

    public const MATCH = 'match';

    public const MISMATCH = 'mismatch';

    public const ERROR = 'error';

    /** A verification still waiting after this many hours becomes an error. */
    public const WAIT_LIMIT_HOURS = 24;

    protected $fillable = [
        'app_instance_id', 'command_id', 'epoch', 'snapshot_file', 'taken_at', 'duration_ms', 'shop_result',
        'status', 'differing', 'error', 'checked_at',
    ];

    protected function casts(): array
    {
        return [
            'taken_at' => 'datetime',
            'duration_ms' => 'integer',
            'shop_result' => 'array',
            'differing' => 'array',
            'checked_at' => 'datetime',
        ];
    }

    public function instance(): BelongsTo
    {
        return $this->belongsTo(AppInstance::class, 'app_instance_id');
    }

    public function isWaiting(): bool
    {
        return $this->status === self::WAITING;
    }

    /** When the check counts: the comparison time, else when the shop took its snapshot. */
    public function at(): ?\Illuminate\Support\Carbon
    {
        return $this->checked_at ?? $this->taken_at ?? $this->created_at;
    }

    /** @return array<string, mixed> */
    public function summary(): array
    {
        return [
            'id' => $this->id,
            'command_id' => $this->command_id,
            'status' => $this->status,
            'snapshot_file' => $this->snapshot_file,
            'taken_at' => $this->taken_at?->toIso8601String(),
            'checked_at' => $this->checked_at?->toIso8601String(),
            'created_at' => $this->created_at?->toIso8601String(),
            'duration_ms' => $this->duration_ms,
            'tables_count' => count($this->shop_result ?? []),
            'differing' => $this->differing ?? [],
            'error' => $this->error,
        ];
    }
}
