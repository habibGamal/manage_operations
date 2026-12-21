<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

/**
 * A backup problem that started (agent-protocol 9.4). Open while `resolved_at` is null.
 */
class BackupAlert extends Model
{
    public const BEHIND = 'behind';

    public const SILENT = 'silent';

    public const CHAIN = 'chain';

    public const FULL_COPY = 'full_copy';

    public const VERIFY = 'verify';

    public const SHADOW = 'shadow';

    public const KEYS = [self::BEHIND, self::SILENT, self::CHAIN, self::FULL_COPY, self::VERIFY, self::SHADOW];

    /** Arabic title shown on the card and in the mail subject. */
    public const TITLES = [
        self::BEHIND => 'توقّف وصول النسخ الاحتياطية',
        self::SILENT => 'انقطاع اتصال المتجر',
        self::CHAIN => 'خلل في سلسلة النسخ الاحتياطي',
        self::FULL_COPY => 'تأخّر النسخة الكاملة',
        self::VERIFY => 'فحص مطابقة قاعدة البيانات',
        self::SHADOW => 'خطأ في قاعدة الظل',
    ];

    protected $fillable = ['app_instance_id', 'key', 'detail', 'started_at', 'notified_at', 'resolved_at', 'resolved_notified_at'];

    protected function casts(): array
    {
        return [
            'started_at' => 'datetime',
            'notified_at' => 'datetime',
            'resolved_at' => 'datetime',
            'resolved_notified_at' => 'datetime',
        ];
    }

    public function instance(): BelongsTo
    {
        return $this->belongsTo(AppInstance::class, 'app_instance_id');
    }

    public function title(): string
    {
        return self::TITLES[$this->key] ?? $this->key;
    }

    /** @return array<string, mixed> */
    public function summary(): array
    {
        return [
            'id' => $this->id,
            'key' => $this->key,
            'title' => $this->title(),
            'detail' => $this->detail,
            'started_at' => $this->started_at?->toIso8601String(),
        ];
    }
}
