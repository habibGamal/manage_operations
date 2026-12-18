<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

class Agent extends Model
{
    public const ONLINE_SECONDS = 90;

    protected $fillable = [
        'app_instance_id',
        'key_hash',
        'agent_version',
        'hostname',
        'enrolled_at',
        'last_heartbeat_at',
        'last_status',
        'presence_online',
    ];

    protected $hidden = ['key_hash'];

    protected function casts(): array
    {
        return [
            'enrolled_at' => 'datetime',
            'last_heartbeat_at' => 'datetime',
            'last_status' => 'array',
            'presence_online' => 'boolean',
        ];
    }

    public function instance(): BelongsTo
    {
        return $this->belongsTo(AppInstance::class, 'app_instance_id');
    }

    public static function hashKey(string $key): string
    {
        return hash('sha256', $key);
    }

    public function isOnline(): bool
    {
        return $this->last_heartbeat_at !== null
            && $this->last_heartbeat_at->gt(now()->subSeconds(self::ONLINE_SECONDS));
    }

    /**
     * Shape shared by the Inertia props and the broadcast payload.
     *
     * @return array<string, mixed>
     */
    public function summary(): array
    {
        $status = $this->last_status ?? [];

        return [
            'instance_id' => $this->app_instance_id,
            'online' => $this->isOnline(),
            'agent_version' => $this->agent_version,
            'hostname' => $this->hostname,
            'last_heartbeat_at' => $this->last_heartbeat_at?->toIso8601String(),
            'state' => $status['state'] ?? null,
            'current_command_id' => $status['current_command_id'] ?? null,
            'pos_version' => $status['pos_version'] ?? null,
            'disk_free_mb' => $status['disk_free_mb'] ?? null,
            'mariadb' => $status['mariadb'] ?? null,
            'uptime_seconds' => $status['uptime_seconds'] ?? null,
        ];
    }
}
