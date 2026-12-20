<?php

namespace App\Http\Controllers;

use App\Models\AgentCommand;
use App\Models\AppInstance;
use App\Models\BackupPiece;
use App\Services\Backup\BackupStatus;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Log;
use Illuminate\Validation\Rule;
use Inertia\Inertia;
use Inertia\Response;

class AppInstanceController extends Controller
{
    /**
     * Display the app instances management page
     */
    public function index(BackupStatus $backups): Response
    {
        // newest stored piece per instance, in one query
        $latestPieces = BackupPiece::query()
            ->whereIn('id', BackupPiece::query()->selectRaw('max(id)')->groupBy('app_instance_id'))
            ->get()
            ->keyBy('app_instance_id');

        $instances = AppInstance::with(['agent', 'backupSetting'])->orderBy('app_name')->get()->map(function ($instance) use ($backups, $latestPieces) {
            return [
                'id' => $instance->id,
                'app_id' => $instance->app_id,
                'app_name' => $instance->app_name,
                'external_url' => $instance->external_url,
                'status' => $instance->status,
                'status_color' => $instance->status_color,
                'is_online' => $instance->isOnline(),
                'last_ping_formatted' => $instance->getLastPingFormatted(),
                'last_deploy_formatted' => $instance->getLastDeployFormatted(),
                'last_ping_at' => $instance->last_ping_at?->toIso8601String(),
                'last_deploy_at' => $instance->last_deploy_at?->toIso8601String(),
                'is_active' => $instance->is_active,
                'auto_deploy' => $instance->auto_deploy,
                'description' => $instance->description,
                'server_info' => $instance->server_info,
                'agent' => $instance->agent?->summary(),
                'backup' => $backups->summary($instance, $latestPieces->get($instance->id), true, false),
            ];
        });

        return Inertia::render('AppInstances/Index', [
            'server_time' => now()->toIso8601String(),
            'instances' => $instances,
        ]);
    }

    /**
     * Instance detail: agent card and update history.
     */
    public function show(AppInstance $instance, BackupStatus $backups): Response
    {
        $instance->load(['agent', 'backupSetting']);

        return Inertia::render('AppInstances/Show', [
            'instance' => [
                'id' => $instance->id,
                'app_id' => $instance->app_id,
                'app_name' => $instance->app_name,
                'external_url' => $instance->external_url,
                'last_deploy_formatted' => $instance->getLastDeployFormatted(),
            ],
            'agent' => $instance->agent?->summary(),
            'backup' => $backups->summary($instance),
            'pieces' => $instance->backupPieces()
                ->orderByDesc('id')
                ->limit(50)
                ->get()
                ->map(fn (BackupPiece $p) => $p->summary())
                ->all(),
            'chart_pieces' => $instance->backupPieces()
                ->where('received_at', '>=', now()->subDay())
                ->orderBy('id')
                ->limit(300)
                ->get()
                ->map(fn (BackupPiece $p) => $p->summary())
                ->all(),
            'server_time' => now()->toIso8601String(),
            'commands' => $instance->commands()
                ->with('issuer')
                ->latest('issued_at')
                ->limit(30)
                ->get()
                ->map(fn (AgentCommand $c) => $c->summary())
                ->all(),
        ]);
    }

    /**
     * Store a new app instance
     */
    public function store(Request $request): JsonResponse
    {
        $validated = $request->validate([
            'app_id' => 'required|string|unique:app_instances,app_id',
            'app_name' => 'required|string|max:255',
            'external_url' => 'required|url',
            'internal_url' => 'nullable|url',
            'management_secret_key' => 'required|string|min:8',
            'description' => 'nullable|string',
            'auto_deploy' => 'boolean',
            'server_info' => 'nullable|array',
        ]);

        $instance = AppInstance::create($validated);

        return response()->json([
            'success' => true,
            'message' => 'App instance created successfully',
            'instance' => $instance,
        ]);
    }

    /**
     * Update an app instance
     */
    public function update(Request $request, AppInstance $instance): JsonResponse
    {
        $validated = $request->validate([
            'app_id' => ['required', 'string', Rule::unique('app_instances')->ignore($instance->id)],
            'app_name' => 'required|string|max:255',
            'external_url' => 'required|url',
            'internal_url' => 'nullable|url',
            'management_secret_key' => 'required|string|min:8',
            'description' => 'nullable|string',
            'auto_deploy' => 'boolean',
            'is_active' => 'boolean',
            'server_info' => 'nullable|array',
        ]);

        $instance->update($validated);

        return response()->json([
            'success' => true,
            'message' => 'App instance updated successfully',
            'instance' => $instance,
        ]);
    }

    /**
     * Delete an app instance
     */
    public function destroy(AppInstance $instance): JsonResponse
    {
        $instance->delete();

        return response()->json([
            'success' => true,
            'message' => 'App instance deleted successfully',
        ]);
    }

    /**
     * Deploy an app instance
     */
    public function deploy(AppInstance $instance): JsonResponse
    {
        try {
            $url = rtrim($instance->internal_url ?: $instance->external_url, '/').'/api/management/deploy';

            $response = Http::timeout(120)
                ->withHeaders(['X-Management-Key' => $instance->management_secret_key])
                ->post($url);

            if ($response->successful()) {
                $instance->updateDeploy();

                return response()->json([
                    'success' => true,
                    'message' => 'Deployment initiated successfully',
                    'output' => $response->json('output'),
                ]);
            }

            return response()->json([
                'success' => false,
                'message' => 'Deployment failed: '.$response->json('message', 'Unknown error'),
            ], 400);

        } catch (\Exception $e) {
            Log::error('Failed to deploy instance', [
                'instance_id' => $instance->id,
                'error' => $e->getMessage(),
            ]);

            return response()->json([
                'success' => false,
                'message' => 'Deployment failed: '.$e->getMessage(),
            ], 500);
        }
    }

    /**
     * Stop an app instance (enable maintenance mode)
     */
    public function stop(AppInstance $instance): JsonResponse
    {
        try {
            $url = rtrim($instance->internal_url ?: $instance->external_url, '/').'/api/management/stop';

            $response = Http::timeout(30)
                ->withHeaders(['X-Management-Key' => $instance->management_secret_key])
                ->post($url);

            if ($response->successful()) {
                $instance->update(['status' => 'maintenance']);

                return response()->json([
                    'success' => true,
                    'message' => 'App instance stopped successfully',
                    'output' => $response->json('output'),
                ]);
            }

            return response()->json([
                'success' => false,
                'message' => 'Failed to stop instance: '.$response->json('message', 'Unknown error'),
            ], 400);

        } catch (\Exception $e) {
            Log::error('Failed to stop instance', [
                'instance_id' => $instance->id,
                'error' => $e->getMessage(),
            ]);

            return response()->json([
                'success' => false,
                'message' => 'Failed to stop instance: '.$e->getMessage(),
            ], 500);
        }
    }

    /**
     * Start an app instance (disable maintenance mode)
     */
    public function start(AppInstance $instance): JsonResponse
    {
        try {
            $url = rtrim($instance->internal_url ?: $instance->external_url, '/').'/api/management/start';

            $response = Http::timeout(30)
                ->withHeaders(['X-Management-Key' => $instance->management_secret_key])
                ->post($url);

            if ($response->successful()) {
                $instance->update(['status' => 'running']);

                return response()->json([
                    'success' => true,
                    'message' => 'App instance started successfully',
                    'output' => $response->json('output'),
                ]);
            }

            return response()->json([
                'success' => false,
                'message' => 'Failed to start instance: '.$response->json('message', 'Unknown error'),
            ], 400);

        } catch (\Exception $e) {
            Log::error('Failed to start instance', [
                'instance_id' => $instance->id,
                'error' => $e->getMessage(),
            ]);

            return response()->json([
                'success' => false,
                'message' => 'Failed to start instance: '.$e->getMessage(),
            ], 500);
        }
    }

    /**
     * Execute custom script on an app instance
     */
    public function executeCustomScript(Request $request, AppInstance $instance): JsonResponse
    {
        $validated = $request->validate([
            'command' => 'required|string',
            'description' => 'nullable|string',
        ]);

        try {
            $url = rtrim($instance->internal_url ?: $instance->external_url, '/').'/api/management/custom-script';

            $response = Http::timeout(120)
                ->withHeaders(['X-Management-Key' => $instance->management_secret_key])
                ->post($url, $validated);

            if ($response->successful()) {
                return response()->json([
                    'success' => true,
                    'message' => 'Custom script executed successfully',
                    'output' => $response->json('output'),
                ]);
            }

            return response()->json([
                'success' => false,
                'message' => 'Custom script execution failed: '.$response->json('message', 'Unknown error'),
            ], 400);

        } catch (\Exception $e) {
            Log::error('Failed to execute custom script', [
                'instance_id' => $instance->id,
                'command' => $validated['command'],
                'error' => $e->getMessage(),
            ]);

            return response()->json([
                'success' => false,
                'message' => 'Custom script execution failed: '.$e->getMessage(),
            ], 500);
        }
    }

    /**
     * Get status of an app instance
     */
    public function status(AppInstance $instance): JsonResponse
    {
        try {
            $url = rtrim($instance->internal_url ?: $instance->external_url, '/').'/api/management/status';

            $response = Http::timeout(10)
                ->withHeaders(['X-Management-Key' => $instance->management_secret_key])
                ->get($url);

            if ($response->successful()) {
                $data = $response->json();

                // Update instance status
                $instance->update([
                    'status' => $data['status'] ?? 'running',
                    'last_ping_at' => now(),
                ]);

                return response()->json([
                    'success' => true,
                    'status' => $data,
                ]);
            }

            return response()->json([
                'success' => false,
                'message' => 'Failed to get status: '.$response->json('message', 'Unknown error'),
            ], 400);

        } catch (\Exception $e) {
            Log::error('Failed to get instance status', [
                'instance_id' => $instance->id,
                'error' => $e->getMessage(),
            ]);

            return response()->json([
                'success' => false,
                'message' => 'Failed to get status: '.$e->getMessage(),
            ], 500);
        }
    }

    /**
     * Register a new app instance (called by larament instances)
     */
    public function register(Request $request): JsonResponse
    {
        $validated = $request->validate([
            'app_id' => 'required|string',
            'app_name' => 'required|string',
            'external_url' => 'required|url',
            'management_secret_key' => 'required|string',
            'server_info' => 'nullable|array',
        ]);

        $instance = AppInstance::updateOrCreate(
            ['app_id' => $validated['app_id']],
            array_merge($validated, [
                'internal_url' => $validated['external_url'], // Use external URL as internal by default
                'last_ping_at' => now(),
                'status' => 'running',
                'is_active' => true,
            ])
        );

        return response()->json([
            'success' => true,
            'message' => 'App instance registered successfully',
            'instance_id' => $instance->id,
        ]);
    }
}
