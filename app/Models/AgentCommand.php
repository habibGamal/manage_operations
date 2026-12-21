<?php

namespace App\Models;

use App\Enums\CommandStatus;
use Illuminate\Database\Eloquent\Concerns\HasUuids;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;
use Illuminate\Database\Eloquent\Relations\HasMany;

class AgentCommand extends Model
{
    use HasUuids;

    public const TYPE_DEPLOY = 'deploy';

    public const TYPE_PING = 'ping';

    public const TYPE_BACKUP_ENABLE = 'backup.enable';

    public const TYPE_BACKUP_DISABLE = 'backup.disable';

    public const TYPE_BACKUP_NOW = 'backup.now';

    public const TYPE_BACKUP_APPLY_CONFIG = 'backup.apply_config';

    public const TYPE_BACKUP_FULL_NOW = 'backup.full_now';

    public const TYPE_BACKUP_RESTORE = 'backup.restore';

    public const TYPE_BACKUP_VERIFY = 'backup.verify';

    /** Types the generic "send command" endpoint accepts (backup.* go through BackupController). */
    public const TYPES = [self::TYPE_DEPLOY, self::TYPE_PING];

    public const BACKUP_TYPES = [
        self::TYPE_BACKUP_ENABLE,
        self::TYPE_BACKUP_DISABLE,
        self::TYPE_BACKUP_NOW,
        self::TYPE_BACKUP_APPLY_CONFIG,
        self::TYPE_BACKUP_FULL_NOW,
        self::TYPE_BACKUP_RESTORE,
        self::TYPE_BACKUP_VERIFY,
    ];

    protected $fillable = [
        'app_instance_id',
        'type',
        'args',
        'status',
        'issued_by',
        'issued_by_label',
        'issued_at',
        'expires_at',
        'delivered_at',
        'started_at',
        'finished_at',
        'exit_code',
        'message',
        'pos_version_before',
        'pos_version_after',
        'last_seq',
    ];

    protected function casts(): array
    {
        return [
            'args' => 'array',
            'status' => CommandStatus::class,
            'issued_at' => 'datetime',
            'expires_at' => 'datetime',
            'delivered_at' => 'datetime',
            'started_at' => 'datetime',
            'finished_at' => 'datetime',
            'exit_code' => 'integer',
            'last_seq' => 'integer',
        ];
    }

    public function instance(): BelongsTo
    {
        return $this->belongsTo(AppInstance::class, 'app_instance_id');
    }

    public function issuer(): BelongsTo
    {
        return $this->belongsTo(User::class, 'issued_by');
    }

    public function events(): HasMany
    {
        return $this->hasMany(AgentCommandEvent::class, 'command_id')->orderBy('seq');
    }

    public function durationSeconds(): ?int
    {
        if (! $this->started_at) {
            return null;
        }

        return (int) $this->started_at->diffInSeconds($this->finished_at ?? now(), true);
    }

    /**
     * @return array<string, mixed>
     */
    public function summary(): array
    {
        return [
            'id' => $this->id,
            'instance_id' => $this->app_instance_id,
            'type' => $this->type,
            'status' => $this->status->value,
            'issued_by' => $this->issuer?->name,
            'issued_by_label' => $this->issued_by_label,
            'issued_at' => $this->issued_at?->toIso8601String(),
            'expires_at' => $this->expires_at?->toIso8601String(),
            'delivered_at' => $this->delivered_at?->toIso8601String(),
            'started_at' => $this->started_at?->toIso8601String(),
            'finished_at' => $this->finished_at?->toIso8601String(),
            'duration_seconds' => $this->durationSeconds(),
            'exit_code' => $this->exit_code,
            'message' => $this->message,
            'pos_version_before' => $this->pos_version_before,
            'pos_version_after' => $this->pos_version_after,
            'last_seq' => $this->last_seq,
        ];
    }
}
