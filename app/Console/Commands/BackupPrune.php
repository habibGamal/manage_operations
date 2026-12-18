<?php

namespace App\Console\Commands;

use App\Services\Backup\BackupRetention;
use Illuminate\Console\Command;

class BackupPrune extends Command
{
    protected $signature = 'backup:prune';

    protected $description = 'Apply backup retention: old full copies, unneeded pieces, stale uploads, old restore files';

    public function handle(BackupRetention $retention): int
    {
        $result = $retention->run();

        $this->info(sprintf(
            'Deleted %d stale upload(s), %d full copy(ies), %d piece(s), %d restore file(s).',
            $result['stale_fulls'], $result['fulls'], $result['pieces'], $result['restores'],
        ));

        return self::SUCCESS;
    }
}
