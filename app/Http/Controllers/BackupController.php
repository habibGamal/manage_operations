<?php

namespace App\Http\Controllers;

use App\Models\AppInstance;
use App\Models\BackupSetting;
use App\Services\Backup\BackupManager;
use Illuminate\Http\RedirectResponse;
use Illuminate\Http\Request;
use Illuminate\Validation\Rule;

/**
 * Operator actions for the cloud backup card (the commands are signed and queued for the agent).
 */
class BackupController extends Controller
{
    public function __construct(private BackupManager $backups) {}

    public function enable(Request $request, AppInstance $instance): RedirectResponse
    {
        $data = $request->validate([
            'interval_minutes' => ['required', 'integer', Rule::in(BackupSetting::INTERVALS)],
        ]);

        if ($denied = $this->requireAgent($instance)) {
            return $denied;
        }

        $this->backups->enable($instance, (int) $data['interval_minutes'], $request->user());

        return back()->with('success', 'تم تفعيل النسخ الاحتياطي السحابي، وسيبدأ الوكيل تنفيذه عند أول اتصال');
    }

    public function disable(Request $request, AppInstance $instance): RedirectResponse
    {
        if ($denied = $this->requireAgent($instance)) {
            return $denied;
        }

        $this->backups->disable($instance, $request->user());

        return back()->with('success', 'تم إيقاف النسخ الاحتياطي السحابي');
    }

    public function now(Request $request, AppInstance $instance): RedirectResponse
    {
        if ($denied = $this->requireAgent($instance)) {
            return $denied;
        }

        if (! $instance->backupSetting?->enabled) {
            return back()->with('error', 'النسخ الاحتياطي السحابي غير مفعّل لهذا المتجر');
        }

        $this->backups->backupNow($instance, $request->user());

        return back()->with('success', 'تم إرسال أمر النسخ الآن إلى المتجر');
    }

    public function applyConfig(Request $request, AppInstance $instance): RedirectResponse
    {
        if ($denied = $this->requireAgent($instance)) {
            return $denied;
        }

        $this->backups->applyConfig($instance, $request->user());

        return back()->with('success', 'تم إرسال أمر إعادة تشغيل قاعدة البيانات إلى المتجر');
    }

    private function requireAgent(AppInstance $instance): ?RedirectResponse
    {
        return $instance->agent ? null : back()->with('error', 'لم يُثبَّت وكيل Turbo على هذا المتجر بعد');
    }
}
