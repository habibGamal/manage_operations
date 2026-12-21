<?php

namespace App\Http\Controllers\Api\Agent;

use App\Enums\CommandStatus;
use App\Http\Controllers\Controller;
use App\Models\Agent;
use App\Models\AgentCommand;
use App\Models\BackupSetting;
use App\Services\Backup\BackupManager;
use App\Services\Backup\ShadowDatabase;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\Validator;
use Illuminate\Validation\Rule;

/**
 * `POST /api/agent/v1/backup/requests`: the shop's POS asks for a backup action (agent-protocol 9.3).
 * It runs the same BackupManager methods as the web buttons, so the server stays the only place that
 * creates epochs and signed commands.
 */
class BackupRequestController extends Controller
{
    private const TYPES = [
        'enable' => AgentCommand::TYPE_BACKUP_ENABLE,
        'disable' => AgentCommand::TYPE_BACKUP_DISABLE,
        'now' => AgentCommand::TYPE_BACKUP_NOW,
        'verify' => AgentCommand::TYPE_BACKUP_VERIFY,
    ];

    public function __invoke(Request $request, BackupManager $backups): JsonResponse
    {
        // Validated by hand so the answer is JSON 422 even when the client sends no `Accept` header.
        $validator = Validator::make($request->all(), [
            'action' => ['required', 'string', Rule::in(array_keys(self::TYPES))],
            'interval_minutes' => ['nullable', 'integer', Rule::in(BackupSetting::INTERVALS)],
            'by' => ['nullable', 'string', 'max:191'],
        ]);

        if ($validator->fails()) {
            return response()->json(['error' => 'validation_failed', 'errors' => $validator->errors()], 422);
        }

        $data = $validator->validated();

        /** @var Agent $agent */
        $agent = $request->attributes->get('agent');
        $instance = $agent->instance;
        $setting = BackupSetting::query()->where('app_instance_id', $instance->id)->first();
        $label = $this->label($data['by'] ?? null);
        $action = $data['action'];

        if (in_array($action, ['now', 'verify'], true) && ! $setting?->enabled) {
            return response()->json(['error' => 'backup_not_enabled'], 422);
        }

        if ($action === 'verify' && ! ShadowDatabase::enabled()) {
            return response()->json(['error' => 'shadow_off'], 422);
        }

        $interval = (int) ($data['interval_minutes'] ?? $setting?->interval_minutes ?? BackupSetting::DEFAULT_INTERVAL);

        // "busy": the same command is still waiting for the shop (queued or delivered).
        $busy = $instance->commands()
            ->where('type', self::TYPES[$action])
            ->whereIn('status', [CommandStatus::Queued->value, CommandStatus::Delivered->value])
            ->where('expires_at', '>', now())
            ->get()
            ->contains(fn (AgentCommand $c) => $action !== 'enable' || ($c->args['interval_minutes'] ?? null) === $interval);

        if ($busy) {
            return response()->json(['error' => 'busy'], 409);
        }

        $command = match ($action) {
            'enable' => $backups->enable($instance, $interval, null, $label),
            'disable' => $backups->disable($instance, null, $label),
            'now' => $backups->backupNow($instance, null, $label),
            'verify' => $backups->verify($instance, null, $label),
        };

        return response()->json(['command_id' => $command->id], 201);
    }

    /** The POS user name, cleaned: no control characters, trimmed. */
    private function label(?string $by): ?string
    {
        $clean = trim((string) preg_replace('/[\x00-\x1F\x7F]+/u', ' ', (string) $by));

        return $clean === '' ? null : mb_substr($clean, 0, 191);
    }
}
