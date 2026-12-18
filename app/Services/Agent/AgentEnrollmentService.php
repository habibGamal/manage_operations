<?php

namespace App\Services\Agent;

use App\Models\Agent;
use App\Models\AppInstance;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Str;

class AgentEnrollmentService
{
    public const MAX_SKEW_SECONDS = 300;

    public const NONCE_TTL_SECONDS = 600;

    public function __construct(private CommandSigner $signer) {}

    public function signatureFor(string $secret, string $appId, int|string $timestamp, string $nonce): string
    {
        return hash_hmac('sha256', $appId."\n".$timestamp."\n".$nonce, $secret);
    }

    /**
     * Returns null on success or a short reason code on failure.
     */
    public function verify(AppInstance $instance, int $timestamp, string $nonce, string $signature): ?string
    {
        if (abs(now()->timestamp - $timestamp) > self::MAX_SKEW_SECONDS) {
            return 'stale_timestamp';
        }

        $expected = $this->signatureFor($instance->management_secret_key, $instance->app_id, $timestamp, $nonce);

        if (! hash_equals($expected, strtolower($signature))) {
            return 'bad_signature';
        }

        // Only a valid signature may burn a nonce, so strangers cannot lock real agents out.
        if (! Cache::add("agent-enroll-nonce:{$instance->app_id}:{$nonce}", 1, self::NONCE_TTL_SECONDS)) {
            return 'nonce_replayed';
        }

        return null;
    }

    /**
     * Create or replace the instance's agent credentials.
     *
     * @return array{agent: Agent, key: string}
     */
    public function enroll(AppInstance $instance, string $hostname, string $version): array
    {
        $key = Str::random(64);

        $agent = Agent::updateOrCreate(
            ['app_instance_id' => $instance->id],
            [
                'key_hash' => Agent::hashKey($key),
                'hostname' => $hostname,
                'agent_version' => $version,
                'enrolled_at' => now(),
                'presence_online' => false,
            ],
        );

        return ['agent' => $agent, 'key' => $key];
    }

    /**
     * @return array<string, mixed>
     */
    public function response(AppInstance $instance, string $key): array
    {
        return [
            'agent_key' => $key,
            'instance' => ['app_id' => $instance->app_id, 'app_name' => $instance->app_name],
            'command_public_key' => $this->signer->publicKey(),
            'heartbeat_seconds' => config('agent.heartbeat_seconds'),
            'busy_heartbeat_seconds' => config('agent.busy_heartbeat_seconds'),
            'poll_seconds' => config('agent.poll_seconds'),
        ];
    }
}
