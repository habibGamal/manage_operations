<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

class BackupSetting extends Model
{
    public const INTERVALS = [15, 30, 60];

    public const DEFAULT_INTERVAL = 30;

    public const DEFAULT_FULL_EVERY_DAYS = 7;

    public const DEFAULT_FULL_HOUR = 3;

    protected $fillable = [
        'app_instance_id',
        'enabled',
        'interval_minutes',
        'epoch',
        'enabled_at',
        'enabled_by',
        'health',
        'full_every_days',
        'full_hour',
        'shadow_state',
        'shadow_base_full_id',
        'shadow_next_seq',
        'shadow_applied_seq',
        'shadow_applied_gtid',
        'shadow_applied_at',
        'shadow_error',
        'shadow_built_at',
    ];

    protected function casts(): array
    {
        return [
            'enabled' => 'boolean',
            'interval_minutes' => 'integer',
            'enabled_at' => 'datetime',
            'full_every_days' => 'integer',
            'full_hour' => 'integer',
            'shadow_next_seq' => 'integer',
            'shadow_applied_seq' => 'integer',
            'shadow_applied_at' => 'datetime',
            'shadow_built_at' => 'datetime',
        ];
    }

    public function instance(): BelongsTo
    {
        return $this->belongsTo(AppInstance::class, 'app_instance_id');
    }
}
