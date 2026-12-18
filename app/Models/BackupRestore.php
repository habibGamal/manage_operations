<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Concerns\HasUuids;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

/**
 * A restore file built by the server (agent-protocol 8.8).
 */
class BackupRestore extends Model
{
    use HasUuids;

    public const BUILDING = 'building';

    public const READY = 'ready';

    public const FAILED = 'failed';

    public const SENT = 'sent';

    public const RESTORED = 'restored';

    /** The file was removed by backup:prune (older than 3 days). */
    public const EXPIRED = 'expired';

    protected $fillable = [
        'app_instance_id', 'target_at', 'backup_full_id', 'last_seq', 'size', 'sha256', 'status', 'error', 'path',
        'command_id', 'created_by', 'restored_at',
    ];

    protected function casts(): array
    {
        return [
            'target_at' => 'datetime',
            'last_seq' => 'integer',
            'size' => 'integer',
            'restored_at' => 'datetime',
        ];
    }

    public function instance(): BelongsTo
    {
        return $this->belongsTo(AppInstance::class, 'app_instance_id');
    }

    public function creator(): BelongsTo
    {
        return $this->belongsTo(User::class, 'created_by');
    }

    /** The file can be downloaded or sent to the shop. */
    public function isDownloadable(): bool
    {
        return in_array($this->status, [self::READY, self::SENT, self::RESTORED], true) && $this->path !== null;
    }

    /** @return array<string, mixed> */
    public function summary(): array
    {
        return [
            'id' => $this->id,
            'target_at' => $this->target_at?->toIso8601String(),
            'backup_full_id' => $this->backup_full_id,
            'last_seq' => $this->last_seq,
            'size' => $this->size,
            'sha256' => $this->sha256,
            'status' => $this->status,
            'error' => $this->error,
            'created_by' => $this->creator?->name,
            'created_at' => $this->created_at?->toIso8601String(),
            'restored_at' => $this->restored_at?->toIso8601String(),
            'downloadable' => $this->isDownloadable(),
        ];
    }
}
