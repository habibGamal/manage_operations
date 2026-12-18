<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

class BackupSetting extends Model
{
    public const INTERVALS = [15, 30, 60];

    public const DEFAULT_INTERVAL = 30;

    protected $fillable = [
        'app_instance_id',
        'enabled',
        'interval_minutes',
        'epoch',
        'enabled_at',
        'enabled_by',
        'health',
    ];

    protected function casts(): array
    {
        return [
            'enabled' => 'boolean',
            'interval_minutes' => 'integer',
            'enabled_at' => 'datetime',
        ];
    }

    public function instance(): BelongsTo
    {
        return $this->belongsTo(AppInstance::class, 'app_instance_id');
    }
}
