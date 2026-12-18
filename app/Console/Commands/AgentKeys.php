<?php

namespace App\Console\Commands;

use App\Services\Agent\CommandSigner;
use Illuminate\Console\Command;

class AgentKeys extends Command
{
    protected $signature = 'agent:keys {--force : Overwrite an existing key (agents will reject commands until they re-enroll)}';

    protected $description = 'Generate the Ed25519 key pair used to sign agent commands';

    public function handle(): int
    {
        $path = CommandSigner::keyPath();

        if (is_file($path) && ! $this->option('force')) {
            $this->error("A signing key already exists at {$path}. Use --force to replace it.");

            return self::FAILURE;
        }

        $keypair = sodium_crypto_sign_keypair();
        $secret = sodium_crypto_sign_secretkey($keypair);
        $public = sodium_crypto_sign_publickey($keypair);

        @mkdir(dirname($path), 0700, true);
        file_put_contents($path, base64_encode($secret));
        @chmod($path, 0600);

        $this->info("Signing key written to {$path}");
        $this->line('Public key (base64): '.base64_encode($public));

        return self::SUCCESS;
    }
}
