<?php

namespace App\Http\Controllers\Api\Agent;

use App\Http\Controllers\Controller;
use App\Models\AppInstance;
use App\Services\Agent\AgentEnrollmentService;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;

class EnrollController extends Controller
{
    public function __invoke(Request $request, AgentEnrollmentService $enrollment): JsonResponse
    {
        $data = $request->validate([
            'app_id' => ['required', 'string', 'max:255'],
            'timestamp' => ['required', 'integer'],
            'nonce' => ['required', 'string', 'min:8', 'max:128'],
            'signature' => ['required', 'string', 'max:128'],
            'hostname' => ['nullable', 'string', 'max:255'],
            'agent_version' => ['nullable', 'string', 'max:64'],
        ]);

        $instance = AppInstance::query()
            ->where('app_id', $data['app_id'])
            ->where('is_active', true)
            ->first();

        if (! $instance) {
            return response()->json(['error' => 'unknown_instance'], 404);
        }

        $failure = $enrollment->verify($instance, (int) $data['timestamp'], $data['nonce'], $data['signature']);

        if ($failure !== null) {
            return response()->json(['error' => 'invalid_signature', 'reason' => $failure], 401);
        }

        ['key' => $key] = $enrollment->enroll(
            $instance,
            $data['hostname'] ?? '',
            $data['agent_version'] ?? '',
        );

        return response()->json($enrollment->response($instance, $key));
    }
}
