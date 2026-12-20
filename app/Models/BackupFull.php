<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Concerns\HasUuids;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

/**
 * A full copy of the shop (agent-protocol 8.3): `db` (mariadb-dump) or `files` (tar).
 */
class BackupFull extends Model
{
    use HasUuids;

    public const KIND_DB = 'db';

    public const KIND_FILES = 'files';

    public const KINDS = [self::KIND_DB, self::KIND_FILES];

    public const UPLOADING = 'uploading';

    public const COMPLETE = 'complete';

    public const FAILED = 'failed';

    protected $fillable = [
        'app_instance_id', 'epoch', 'kind', 'status', 'size', 'sha256', 'chunk_size', 'chunks', 'chunks_received',
        'raw_size', 'binlog_file', 'binlog_pos', 'gtid_pos', 'db_charset', 'db_collation', 'made_at', 'last_chunk_at', 'received_at', 'path',
    ];

    protected function casts(): array
    {
        return [
            'size' => 'integer',
            'chunk_size' => 'integer',
            'chunks' => 'integer',
            'chunks_received' => 'integer',
            'raw_size' => 'integer',
            'binlog_pos' => 'integer',
            'made_at' => 'datetime',
            'last_chunk_at' => 'datetime',
            'received_at' => 'datetime',
        ];
    }

    public function instance(): BelongsTo
    {
        return $this->belongsTo(AppInstance::class, 'app_instance_id');
    }

    public function isComplete(): bool
    {
        return $this->status === self::COMPLETE;
    }

    /** Never exposes the disk path. @return array<string, mixed> */
    public function summary(): array
    {
        return [
            'id' => $this->id,
            'kind' => $this->kind,
            'status' => $this->status,
            'epoch' => $this->epoch,
            'size' => $this->size,
            'raw_size' => $this->raw_size,
            'chunks' => $this->chunks,
            'chunks_received' => $this->isComplete() ? $this->chunks : $this->chunks_received,
            'binlog_file' => $this->binlog_file,
            'binlog_pos' => $this->binlog_pos,
            'gtid_pos' => $this->gtid_pos,
            'sha256' => $this->sha256,
            'made_at' => $this->made_at?->toIso8601String(),
            'received_at' => $this->received_at?->toIso8601String(),
        ];
    }
}
