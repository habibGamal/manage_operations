<?php

namespace App\Services\Agent;

use App\Models\AgentCommand;
use RuntimeException;

class CommandSigner
{
    public static function keyPath(): string
    {
        return config('agent.signing_key_path') ?: storage_path('app/private/agent-signing.key');
    }

    /** @return string raw 64 byte Ed25519 secret key */
    public function secretKey(): string
    {
        $path = static::keyPath();

        if (! is_file($path)) {
            throw new RuntimeException('Agent signing key is missing. Run: php artisan agent:keys');
        }

        $secret = base64_decode(trim((string) file_get_contents($path)), true);

        if ($secret === false || strlen($secret) !== SODIUM_CRYPTO_SIGN_SECRETKEYBYTES) {
            throw new RuntimeException('Agent signing key is invalid. Regenerate it with: php artisan agent:keys --force');
        }

        return $secret;
    }

    /** @return string base64 of the 32 byte public key */
    public function publicKey(): string
    {
        return base64_encode(sodium_crypto_sign_publickey_from_secretkey($this->secretKey()));
    }

    /**
     * Build the exact payload bytes once and sign them (detached).
     *
     * @param  array<string, mixed>  $payload
     * @return array{payload: string, signature: string}
     */
    public function sign(array $payload): array
    {
        $bytes = json_encode($payload, JSON_UNESCAPED_UNICODE | JSON_UNESCAPED_SLASHES | JSON_THROW_ON_ERROR);

        return [
            'payload' => base64_encode($bytes),
            'signature' => base64_encode(sodium_crypto_sign_detached($bytes, $this->secretKey())),
        ];
    }

    /**
     * @return array{payload: string, signature: string}
     */
    public function envelope(AgentCommand $command): array
    {
        return $this->sign([
            'id' => $command->id,
            'app_id' => $command->instance->app_id,
            'type' => $command->type,
            'args' => (object) ($command->args ?? []),
            'issued_at' => $command->issued_at->utc()->format('Y-m-d\TH:i:s\Z'),
            'expires_at' => $command->expires_at->utc()->format('Y-m-d\TH:i:s\Z'),
        ]);
    }
}
