<?php

namespace App\Http\Controllers;

use App\Jobs\ShadowRebuild;
use App\Models\AppInstance;
use App\Models\BackupFull;
use App\Models\BackupRestore;
use App\Models\BackupSetting;
use App\Services\Backup\BackupManager;
use App\Services\Backup\BackupStorage;
use App\Services\Backup\RestoreBuilder;
use App\Services\Backup\RestoreManager;
use App\Services\Backup\ShadowDatabase;
use Illuminate\Http\RedirectResponse;
use Illuminate\Http\Request;
use Illuminate\Support\Carbon;
use Illuminate\Validation\Rule;
use Symfony\Component\HttpFoundation\BinaryFileResponse;
use Throwable;

/**
 * Operator actions for the cloud backup card (the commands are signed and queued for the agent).
 */
class BackupController extends Controller
{
    public function __construct(private BackupManager $backups, private RestoreManager $restores) {}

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

    /** «فحص الآن»: ask the shop for its table fingerprints (agent-protocol 9.1). */
    public function verify(Request $request, AppInstance $instance): RedirectResponse
    {
        if ($denied = $this->requireAgent($instance)) {
            return $denied;
        }

        if (! $instance->backupSetting?->enabled) {
            return back()->with('error', 'النسخ الاحتياطي السحابي غير مفعّل لهذا المتجر');
        }

        if (! ShadowDatabase::enabled()) {
            return back()->with('error', 'قاعدة الظل غير مفعّلة على الخادم، ولا يمكن إجراء الفحص');
        }

        $this->backups->verify($instance, $request->user());

        return back()->with('success', 'تم إرسال أمر فحص المطابقة إلى المتجر');
    }

    public function applyConfig(Request $request, AppInstance $instance): RedirectResponse
    {
        if ($denied = $this->requireAgent($instance)) {
            return $denied;
        }

        $this->backups->applyConfig($instance, $request->user());

        return back()->with('success', 'تم إرسال أمر إعادة تشغيل قاعدة البيانات إلى المتجر');
    }

    public function fullNow(Request $request, AppInstance $instance): RedirectResponse
    {
        if ($denied = $this->requireAgent($instance)) {
            return $denied;
        }

        if (! $instance->backupSetting?->enabled) {
            return back()->with('error', 'النسخ الاحتياطي السحابي غير مفعّل لهذا المتجر');
        }

        $this->backups->fullNow($instance, $request->user());

        return back()->with('success', 'تم إرسال أمر النسخة الكاملة إلى المتجر');
    }

    public function rebuildShadow(AppInstance $instance, ShadowDatabase $shadow): RedirectResponse
    {
        if (! ShadowDatabase::enabled()) {
            return back()->with('error', 'قاعدة الظل غير مفعّلة على الخادم');
        }

        if (! BackupFull::query()->where('app_instance_id', $instance->id)->where('kind', BackupFull::KIND_DB)->where('status', BackupFull::COMPLETE)->exists()) {
            return back()->with('error', 'لا توجد نسخة كاملة لقاعدة البيانات لبناء قاعدة الظل منها');
        }

        $shadow->markBuilding($instance);
        ShadowRebuild::dispatch($instance->id);

        return back()->with('success', 'بدأت إعادة بناء قاعدة الظل');
    }

    /** Build a restore file for a target time (Africa/Cairo) or the latest state. */
    public function createRestore(Request $request, AppInstance $instance): RedirectResponse
    {
        $data = $request->validate([
            'mode' => ['required', 'in:latest,time'],
            'target' => ['required_if:mode,time', 'nullable', 'date_format:Y-m-d\TH:i'],
        ]);

        $target = null;

        if ($data['mode'] === 'time') {
            try {
                $target = Carbon::createFromFormat('Y-m-d\TH:i', $data['target'], RestoreBuilder::TIMEZONE)->seconds(59)->utc();
            } catch (Throwable) {
                return back()->withErrors(['target' => 'صيغة الوقت غير صحيحة']);
            }
        }

        try {
            $this->restores->request($instance, $target, $request->user());
        } catch (\InvalidArgumentException $e) {
            return back()->with('error', $e->getMessage());
        }

        return back()->with('success', 'بدأ بناء ملف الاستعادة، وسيظهر في القائمة عند اكتماله');
    }

    /** `backup.restore`: replace the shop database. The operator must type the shop name. */
    public function sendRestore(Request $request, AppInstance $instance, string $restore): RedirectResponse
    {
        $data = $request->validate(['shop_name' => ['required', 'string']]);

        if ($denied = $this->requireAgent($instance)) {
            return $denied;
        }

        $model = BackupRestore::query()->where('app_instance_id', $instance->id)->findOrFail($restore);

        if (trim($data['shop_name']) !== trim($instance->app_name)) {
            return back()->withErrors(['shop_name' => 'اسم المتجر غير مطابق'])->with('error', 'اسم المتجر المكتوب لا يطابق اسم المتجر');
        }

        try {
            $this->restores->sendToShop($model, $request->user());
        } catch (\InvalidArgumentException $e) {
            return back()->with('error', $e->getMessage());
        }

        return back()->with('success', 'تم إرسال أمر الاستعادة إلى المتجر');
    }

    public function downloadRestore(AppInstance $instance, string $restore, BackupStorage $storage): BinaryFileResponse|RedirectResponse
    {
        $model = BackupRestore::query()->where('app_instance_id', $instance->id)->findOrFail($restore);
        $file = $model->path !== null ? $storage->absolute($model->path) : null;

        if (! $model->isDownloadable() || $file === null || ! is_file($file)) {
            return back()->with('error', 'ملف الاستعادة غير متاح');
        }

        $stamp = ($model->target_at ?? $model->created_at)->clone()->setTimezone(RestoreBuilder::TIMEZONE)->format('Ymd-His');

        return response()->download($file, "restore-{$instance->app_id}-{$stamp}.sql.gz", ['Content-Type' => 'application/gzip']);
    }

    public function downloadFull(AppInstance $instance, string $full, BackupStorage $storage): BinaryFileResponse|RedirectResponse
    {
        $model = BackupFull::query()->where('app_instance_id', $instance->id)->findOrFail($full);
        $file = $model->path !== null ? $storage->absolute($model->path) : null;

        if (! $model->isComplete() || $file === null || ! is_file($file)) {
            return back()->with('error', 'الملف غير متاح للتنزيل');
        }

        $ext = $model->kind === BackupFull::KIND_DB ? 'sql.gz' : 'tar.gz';

        return response()->download($file, "{$model->kind}-{$instance->app_id}-".$model->made_at->clone()->utc()->format('Ymd-His').".{$ext}");
    }

    private function requireAgent(AppInstance $instance): ?RedirectResponse
    {
        return $instance->agent ? null : back()->with('error', 'لم يُثبَّت وكيل Turbo على هذا المتجر بعد');
    }
}
