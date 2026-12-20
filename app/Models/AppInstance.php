<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Factories\HasFactory;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\HasMany;
use Illuminate\Database\Eloquent\Relations\HasOne;

class AppInstance extends Model
{
    use HasFactory;

    protected $fillable = [
        'app_id',
        'app_name',
        'external_url',
        'internal_url',
        'management_secret_key',
        'status',
        'description',
        'server_info',
        'last_ping_at',
        'last_deploy_at',
        'auto_deploy',
        'is_active',
    ];

    protected $casts = [
        'server_info' => 'array',
        'last_ping_at' => 'datetime',
        'last_deploy_at' => 'datetime',
        'auto_deploy' => 'boolean',
        'is_active' => 'boolean',
    ];

    public function agent(): HasOne
    {
        return $this->hasOne(Agent::class);
    }

    public function backupSetting(): HasOne
    {
        return $this->hasOne(BackupSetting::class);
    }

    public function backupPieces(): HasMany
    {
        return $this->hasMany(BackupPiece::class);
    }

    public function backupFulls(): HasMany
    {
        return $this->hasMany(BackupFull::class);
    }

    public function backupRestores(): HasMany
    {
        return $this->hasMany(BackupRestore::class);
    }

    public function backupVerifications(): HasMany
    {
        return $this->hasMany(BackupVerification::class);
    }

    public function backupAlerts(): HasMany
    {
        return $this->hasMany(BackupAlert::class);
    }

    public function openBackupAlerts(): HasMany
    {
        return $this->hasMany(BackupAlert::class)->whereNull('resolved_at')->orderBy('started_at');
    }

    public function commands(): HasMany
    {
        return $this->hasMany(AgentCommand::class);
    }

    /**
     * Get the status color for display
     */
    public function getStatusColorAttribute(): string
    {
        return match ($this->status) {
            'running' => 'green',
            'maintenance' => 'yellow',
            'stopped' => 'red',
            'error' => 'red',
            default => 'gray'
        };
    }

    /**
     * Get the formatted last ping time
     */
    public function getLastPingFormatted(): string
    {
        if (! $this->last_ping_at) {
            return 'لم يتصل بعد';
        }

        return $this->last_ping_at->locale('ar')->diffForHumans();
    }

    /**
     * Get the formatted last deploy time
     */
    public function getLastDeployFormatted(): string
    {
        if (! $this->last_deploy_at) {
            return 'لم يُحدَّث بعد';
        }

        return $this->last_deploy_at->locale('ar')->diffForHumans();
    }

    /**
     * Check if the instance is online (pinged recently)
     */
    public function isOnline(): bool
    {
        if (! $this->last_ping_at) {
            return false;
        }

        return $this->last_ping_at->diffInMinutes(now()) <= 5; // Consider online if pinged within 5 minutes
    }

    /**
     * Update the last ping timestamp
     */
    public function updatePing(): void
    {
        $this->update(['last_ping_at' => now()]);
    }

    /**
     * Update the deployment timestamp
     */
    public function updateDeploy(): void
    {
        $this->update(['last_deploy_at' => now()]);
    }

    /**
     * Scope for active instances
     */
    public function scopeActive($query)
    {
        return $query->where('is_active', true);
    }

    /**
     * Scope for online instances
     */
    public function scopeOnline($query)
    {
        return $query->where('last_ping_at', '>=', now()->subMinutes(5));
    }

    /**
     * Scope for instances by status
     */
    public function scopeByStatus($query, string $status)
    {
        return $query->where('status', $status);
    }
}
