<?php

namespace App\Http\Controllers\Api\Agent;

use App\Http\Controllers\Controller;
use App\Models\Agent;
use App\Models\AgentCommand;
use App\Services\Agent\CommandEventIngestor;
use App\Services\Agent\CommandQueue;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;
use Illuminate\Http\Response;

class CommandController extends Controller
{
    public function next(Request $request, CommandQueue $queue): JsonResponse|Response
    {
        /** @var Agent $agent */
        $agent = $request->attributes->get('agent');

        $envelope = $queue->next($agent);

        return $envelope ? response()->json($envelope) : response()->noContent();
    }

    public function events(Request $request, string $id, CommandEventIngestor $ingestor): JsonResponse
    {
        /** @var Agent $agent */
        $agent = $request->attributes->get('agent');

        $command = AgentCommand::query()
            ->where('id', $id)
            ->where('app_instance_id', $agent->app_instance_id)
            ->first();

        if (! $command) {
            return response()->json(['error' => 'not_found'], 404);
        }

        $data = $request->validate([
            'events' => ['required', 'array', 'min:1', 'max:1000'],
            'events.*.seq' => ['required', 'integer', 'min:1'],
            'events.*.type' => ['required', 'in:accepted,step,log,finished'],
            'events.*.at' => ['required', 'date'],
            'events.*.data' => ['nullable', 'array'],
        ]);

        $lastSeq = $ingestor->ingest($command, $data['events']);

        return response()->json(['ok' => true, 'last_seq' => $lastSeq]);
    }
}
