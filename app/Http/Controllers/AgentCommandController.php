<?php

namespace App\Http\Controllers;

use App\Models\AgentCommand;
use App\Models\AppInstance;
use App\Services\Agent\CommandDispatcher;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\RedirectResponse;
use Illuminate\Http\Request;
use Inertia\Inertia;
use Inertia\Response;

class AgentCommandController extends Controller
{
    private const SHOW_EVENT_LIMIT = 5000;

    private const CATCHUP_LIMIT = 2000;

    public function __construct(private CommandDispatcher $dispatcher) {}

    /**
     * Queue a deploy/ping command for one instance and open its live page.
     */
    public function store(Request $request, AppInstance $instance): RedirectResponse
    {
        $data = $request->validate(['type' => ['required', 'in:'.implode(',', AgentCommand::TYPES)]]);

        if (! $instance->agent) {
            return back()->with('error', 'لم يُثبَّت وكيل Turbo على هذا المتجر بعد');
        }

        $command = $this->dispatcher->activeCommand($instance, $data['type'])
            ?? $this->dispatcher->dispatch($instance, $data['type'], $request->user());

        return redirect()->route('app-instances.commands.show', [$instance, $command]);
    }

    /**
     * One deploy command per selected instance, then the bulk progress page.
     */
    public function bulkDeploy(Request $request): RedirectResponse
    {
        $data = $request->validate([
            'ids' => ['required', 'array', 'min:1'],
            'ids.*' => ['integer', 'exists:app_instances,id'],
        ]);

        $commandIds = [];

        AppInstance::query()->with('agent')->whereIn('id', $data['ids'])->get()->each(
            function (AppInstance $instance) use (&$commandIds, $request) {
                if (! $instance->agent) {
                    return;
                }

                $command = $this->dispatcher->activeCommand($instance, AgentCommand::TYPE_DEPLOY)
                    ?? $this->dispatcher->dispatch($instance, AgentCommand::TYPE_DEPLOY, $request->user());

                $commandIds[] = $command->id;
            }
        );

        if ($commandIds === []) {
            return back()->with('error', 'لا يوجد وكيل مُثبَّت على أي من المتاجر المحددة');
        }

        return redirect()->route('agent-commands.bulk', ['ids' => $commandIds]);
    }

    public function show(AppInstance $instance, AgentCommand $command): Response
    {
        $this->ensureBelongs($instance, $command);

        $command->load('issuer');

        $total = $command->events()->count();
        $events = $command->events()->reorder('seq', 'desc')->limit(self::SHOW_EVENT_LIMIT)->get()->reverse()->values();

        return Inertia::render('Commands/Show', [
            'instance' => $this->instanceProps($instance),
            'agent' => $instance->agent?->summary(),
            'command' => $command->summary(),
            'events' => $events->map->toPayload()->all(),
            'truncated' => $total > self::SHOW_EVENT_LIMIT,
            'server_time' => now()->toIso8601String(),
        ]);
    }

    /**
     * Catch-up for the live page after a websocket gap or reconnect.
     */
    public function events(Request $request, AppInstance $instance, AgentCommand $command): JsonResponse
    {
        $this->ensureBelongs($instance, $command);

        $after = max(0, (int) $request->query('after', 0));

        $events = $command->events()->where('seq', '>', $after)->limit(self::CATCHUP_LIMIT)->get();

        return response()->json([
            'events' => $events->map->toPayload()->all(),
            'command' => $command->fresh()->load('issuer')->summary(),
        ]);
    }

    /**
     * Bulk progress: one row per command (ids passed as ?ids[]=).
     */
    public function bulk(Request $request): Response
    {
        $ids = array_values(array_filter((array) $request->query('ids', []), 'is_string'));

        $commands = AgentCommand::query()
            ->with(['instance.agent', 'issuer'])
            ->whereIn('id', $ids)
            ->get()
            ->sortBy(fn (AgentCommand $c) => $c->instance->app_name)
            ->values();

        return Inertia::render('Commands/Bulk', [
            'rows' => $commands->map(fn (AgentCommand $c) => [
                'command' => $c->summary(),
                'instance' => $this->instanceProps($c->instance),
                'agent' => $c->instance->agent?->summary(),
                'events' => $c->events()->whereIn('type', ['accepted', 'step', 'finished'])->get()->map->toPayload()->all(),
            ])->all(),
        ]);
    }

    private function ensureBelongs(AppInstance $instance, AgentCommand $command): void
    {
        abort_unless($command->app_instance_id === $instance->id, 404);
    }

    /** @return array<string, mixed> */
    private function instanceProps(AppInstance $instance): array
    {
        return [
            'id' => $instance->id,
            'app_id' => $instance->app_id,
            'app_name' => $instance->app_name,
        ];
    }
}
