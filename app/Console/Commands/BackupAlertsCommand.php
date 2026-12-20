<?php

namespace App\Console\Commands;

use App\Services\Backup\BackupAlerts;
use Illuminate\Console\Command;

class BackupAlertsCommand extends Command
{
    protected $signature = 'backup:alerts';

    protected $description = 'Open and resolve backup alerts and send their e-mails (every 5 minutes)';

    public function handle(BackupAlerts $alerts): int
    {
        $result = $alerts->run();

        $this->info(sprintf('Opened %d, resolved %d alert(s); sent %d mail(s).', $result['opened'], $result['resolved'], $result['mails']));

        return self::SUCCESS;
    }
}
