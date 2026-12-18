<?php

namespace App\Enums;

enum CommandStatus: string
{
    case Queued = 'queued';
    case Delivered = 'delivered';
    case Running = 'running';
    case Succeeded = 'succeeded';
    case Failed = 'failed';
    case Rejected = 'rejected';
    case Expired = 'expired';

    public function isActive(): bool
    {
        return in_array($this, [self::Queued, self::Delivered, self::Running], true);
    }

    public function isFinal(): bool
    {
        return ! $this->isActive();
    }

    /** @return list<string> */
    public static function activeValues(): array
    {
        return [self::Queued->value, self::Delivered->value, self::Running->value];
    }
}
