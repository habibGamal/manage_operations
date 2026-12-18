<?php

namespace Tests\Feature\Agent;

use App\Models\Agent;
use App\Models\AppInstance;
use App\Services\Agent\AgentEnrollmentService;

trait InteractsWithAgents
{
    protected string $keyPath;

    protected function setUpInteractsWithAgents(): void
    {
        $this->keyPath = sys_get_temp_dir().'/agent-test-'.uniqid().'.key';
        config(['agent.signing_key_path' => $this->keyPath]);
        $this->artisan('agent:keys')->assertSuccessful();
    }

    protected function tearDownInteractsWithAgents(): void
    {
        @unlink($this->keyPath);
    }

    /** @return array{0: AppInstance, 1: Agent, 2: string} */
    protected function enrolledAgent(array $instanceAttributes = []): array
    {
        $instance = AppInstance::factory()->create($instanceAttributes);
        ['agent' => $agent, 'key' => $key] = app(AgentEnrollmentService::class)->enroll($instance, 'turbo-pos', '0.1.0');

        return [$instance, $agent, $key];
    }

    /** @return array<string, string> */
    protected function bearer(string $key): array
    {
        return ['Authorization' => 'Bearer '.$key, 'X-Agent-Version' => '0.1.0'];
    }

    /** @return array<string, mixed> */
    protected function enrollBody(AppInstance $instance, ?int $timestamp = null, ?string $nonce = null, ?string $secret = null): array
    {
        $timestamp ??= now()->timestamp;
        $nonce ??= bin2hex(random_bytes(8));

        return [
            'app_id' => $instance->app_id,
            'timestamp' => $timestamp,
            'nonce' => $nonce,
            'signature' => hash_hmac('sha256', $instance->app_id."\n".$timestamp."\n".$nonce, $secret ?? $instance->management_secret_key),
            'hostname' => 'turbo-pos',
            'agent_version' => '0.1.0',
        ];
    }
}
