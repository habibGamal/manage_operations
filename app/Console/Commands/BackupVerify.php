<?php

namespace App\Console\Commands;

use App\Services\Backup\BackupVerifier;
use Illuminate\Console\Command;

class BackupVerify extends Command
{
    protected $signature = 'backup:verify';

    protected $description = 'Ask every shop with an active backup and a shadow database for its table fingerprints (nightly check)';

    public function handle(BackupVerifier $verifier): int
    {
        $this->info(sprintf('Issued backup.verify to %d shop(s).', $verifier->issueScheduled()));

        return self::SUCCESS;
    }
}
