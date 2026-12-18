<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

class BackupPiece extends Model
{
    protected $fillable = [
        'app_instance_id',
        'epoch',
        'seq',
        'binlog_file',
        'sha256',
        'chain',
        'gtid_from',
        'gtid_to',
        'size',
        'raw_size',
        'path',
        'received_at',
    ];

    protected function casts(): array
    {
        return [
            'seq' => 'integer',
            'size' => 'integer',
            'raw_size' => 'integer',
            'received_at' => 'datetime',
        ];
    }

    public function instance(): BelongsTo
    {
        return $this->belongsTo(AppInstance::class, 'app_instance_id');
    }

    /**
     * Shape shared by the Inertia props and the broadcast payload (never exposes the disk path).
     *
     * @return array<string, mixed>
     */
    public function summary(): array
    {
        return [
            'id' => $this->id,
            'epoch' => $this->epoch,
            'seq' => $this->seq,
            'binlog_file' => $this->binlog_file,
            'gtid_from' => $this->gtid_from,
            'gtid_to' => $this->gtid_to,
            'size' => $this->size,
            'raw_size' => $this->raw_size,
            'sha256' => $this->sha256,
            'received_at' => $this->received_at?->toIso8601String(),
        ];
    }
}
