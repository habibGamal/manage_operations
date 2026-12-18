<?php

namespace App\Http\Controllers\Api\Agent;

use App\Http\Controllers\Controller;
use App\Models\Agent;
use App\Services\Agent\AgentPresence;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;

class HeartbeatController extends Controller
{
    public function __invoke(Request $request, AgentPresence $presence): JsonResponse
    {
        $data = $request->validate([
            'agent_version' => ['nullable', 'string', 'max:64'],
            'state' => ['required', 'in:idle,busy'],
            'current_command_id' => ['nullable', 'string', 'max:64'],
            'pos_version' => ['nullable', 'string', 'max:128'],
            'disk_free_mb' => ['nullable', 'integer', 'min:0'],
            'mariadb' => ['nullable', 'in:up,down'],
            'uptime_seconds' => ['nullable', 'integer', 'min:0'],
            'backup' => ['nullable', 'array'],
        ]);

        /** @var Agent $agent */
        $agent = $request->attributes->get('agent');

        $presence->heartbeat($agent, $data);

        return response()->json(['ok' => true, 'server_time' => now()->utc()->format('Y-m-d\TH:i:s\Z')]);
    }
}
