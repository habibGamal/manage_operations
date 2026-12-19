import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { formatDateTime } from '@/lib/agent';
import {
    formatBytes,
    formatSpeed,
    FULL_KIND_LABELS,
    FULL_STATUS_LABELS,
    RESTORE_STATUS_LABELS,
    SHADOW_STATE_LABELS,
    toCairoInput,
} from '@/lib/backup';
import type { BackupRestoreSummary, BackupSummary } from '@/types/agent';
import { router } from '@inertiajs/react';
import { Archive, Download, History, RefreshCw, Undo2 } from 'lucide-react';
import { useState } from 'react';

interface Props {
    instanceId: number;
    shopName: string;
    backup: BackupSummary;
    hasAgent: boolean;
}

const STATUS_CLASSES: Record<string, string> = {
    complete: 'bg-green-100 text-green-800 dark:bg-green-950 dark:text-green-300',
    ready: 'bg-green-100 text-green-800 dark:bg-green-950 dark:text-green-300',
    restored: 'bg-green-100 text-green-800 dark:bg-green-950 dark:text-green-300',
    in_sync: 'bg-green-100 text-green-800 dark:bg-green-950 dark:text-green-300',
    uploading: 'bg-blue-100 text-blue-800 dark:bg-blue-950 dark:text-blue-300',
    building: 'bg-blue-100 text-blue-800 dark:bg-blue-950 dark:text-blue-300',
    sent: 'bg-blue-100 text-blue-800 dark:bg-blue-950 dark:text-blue-300',
    behind: 'bg-amber-100 text-amber-900 dark:bg-amber-950 dark:text-amber-200',
    failed: 'bg-red-100 text-red-800 dark:bg-red-950 dark:text-red-300',
    error: 'bg-red-100 text-red-800 dark:bg-red-950 dark:text-red-300',
    expired: 'bg-muted text-muted-foreground',
    off: 'bg-muted text-muted-foreground',
};

function StatusBadge({ status, label }: { status: string; label: string }) {
    return (
        <Badge variant="secondary" className={STATUS_CLASSES[status] ?? ''}>
            {label}
        </Badge>
    );
}

function Progress({ percent }: { percent: number }) {
    return (
        <div className="h-2 overflow-hidden rounded-full bg-muted" role="progressbar" aria-valuenow={percent} aria-valuemin={0} aria-valuemax={100}>
            <div className="h-full rounded-full bg-blue-600 transition-all duration-500" style={{ width: `${percent}%` }} />
        </div>
    );
}

/** Full copies, shadow database and restore (agent-protocol 8). */
export function BackupFullSection({ instanceId, shopName, backup, hasAgent }: Props) {
    const [sending, setSending] = useState(false);
    const [mode, setMode] = useState<'latest' | 'time'>('latest');
    const [target, setTarget] = useState('');
    const [restoreTarget, setRestoreTarget] = useState<BackupRestoreSummary | null>(null);
    const [typedName, setTypedName] = useState('');

    const shadow = backup.shadow;
    const hasDbCopy = backup.fulls.some((f) => f.kind === 'db' && f.status === 'complete');
    const windowFrom = backup.restore_window ? toCairoInput(backup.restore_window.from) : undefined;
    const windowTo = toCairoInput(new Date());
    const upload = backup.full_upload;

    const post = (name: string, params: Array<string | number>, data: Record<string, string> = {}, done?: () => void) => {
        setSending(true);
        router.post(route(name, [instanceId, ...params]), data, {
            preserveScroll: true,
            onSuccess: done,
            onFinish: () => setSending(false),
        });
    };

    return (
        <>
            <div className="space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-3">
                    <h3 className="flex items-center gap-2 text-sm font-medium">
                        <Archive className="size-4" />
                        النسخ الكاملة
                    </h3>
                    <Button
                        variant="outline"
                        size="sm"
                        disabled={!backup.enabled || !hasAgent || sending}
                        onClick={() => post('app-instances.backup.full-now', [])}
                    >
                        <Archive className="size-4" />
                        نسخة كاملة الآن
                    </Button>
                </div>

                <p className="text-sm text-muted-foreground">
                    تُؤخذ نسخة كاملة كل {backup.full_every_days} أيام عند الساعة {backup.full_hour}:00 بتوقيت المتجر
                    {backup.next_full_at && <> · النسخة الكاملة التالية: {formatDateTime(backup.next_full_at)}</>}
                </p>

                {upload && (
                    <div className="space-y-1.5">
                        <div className="flex items-center justify-between text-sm">
                            <span>
                                جارٍ رفع نسخة كاملة ({FULL_KIND_LABELS[upload.kind] ?? upload.kind}) · الجزء {upload.chunk} من {upload.chunks}
                            </span>
                            <span className="text-muted-foreground">
                                {upload.percent}٪ · {formatSpeed(upload.kbps)}
                            </span>
                        </div>
                        <Progress percent={upload.percent} />
                    </div>
                )}

                {backup.fulls.length === 0 ? (
                    <p className="text-sm text-muted-foreground">لم تُستلم أي نسخة كاملة بعد</p>
                ) : (
                    <Table>
                        <TableHeader>
                            <TableRow>
                                <TableHead className="text-start">النوع</TableHead>
                                <TableHead className="text-start">وقت النسخة</TableHead>
                                <TableHead className="text-start">الحجم</TableHead>
                                <TableHead className="text-start">الحالة</TableHead>
                                <TableHead className="text-start">التنزيل</TableHead>
                            </TableRow>
                        </TableHeader>
                        <TableBody>
                            {backup.fulls.map((f) => (
                                <TableRow key={f.id}>
                                    <TableCell className="font-medium">{FULL_KIND_LABELS[f.kind] ?? f.kind}</TableCell>
                                    <TableCell className="text-sm">{formatDateTime(f.made_at)}</TableCell>
                                    <TableCell className="text-sm">{formatBytes(f.size)}</TableCell>
                                    <TableCell className="min-w-40 text-sm">
                                        <StatusBadge status={f.status} label={FULL_STATUS_LABELS[f.status] ?? f.status} />
                                        {f.status === 'uploading' && f.chunks > 0 && (
                                            <div className="mt-1.5">
                                                <Progress percent={Math.round((f.chunks_received / f.chunks) * 100)} />
                                            </div>
                                        )}
                                    </TableCell>
                                    <TableCell>
                                        {f.status === 'complete' ? (
                                            <Button asChild variant="ghost" size="sm">
                                                <a href={route('app-instances.backup.fulls.download', [instanceId, f.id])}>
                                                    <Download className="size-4" />
                                                    تنزيل
                                                </a>
                                            </Button>
                                        ) : (
                                            '—'
                                        )}
                                    </TableCell>
                                </TableRow>
                            ))}
                        </TableBody>
                    </Table>
                )}
            </div>

            {shadow && (
                <div className="space-y-3">
                    <div className="flex flex-wrap items-center justify-between gap-3">
                        <h3 className="flex items-center gap-2 text-sm font-medium">
                            <RefreshCw className="size-4" />
                            قاعدة الظل
                        </h3>
                        {shadow.enabled && (
                            <Button
                                variant="outline"
                                size="sm"
                                disabled={!hasDbCopy || shadow.state === 'building' || sending}
                                onClick={() => post('app-instances.backup.shadow.rebuild', [])}
                            >
                                <RefreshCw className="size-4" />
                                إعادة بناء
                            </Button>
                        )}
                    </div>

                    {!shadow.enabled ? (
                        <p className="text-sm text-muted-foreground">
                            قاعدة الظل متوقفة على هذا الخادم. لتفعيلها اضبط بيانات مستخدم قاعدة البيانات في إعدادات الخادم (SHADOW_DB_USERNAME) كما في دليل التشغيل.
                        </p>
                    ) : (
                        <>
                            <dl className="grid grid-cols-2 gap-4 text-sm md:grid-cols-4">
                                <div>
                                    <dt className="text-xs text-muted-foreground">الحالة</dt>
                                    <dd>
                                        <StatusBadge status={shadow.state} label={SHADOW_STATE_LABELS[shadow.state] ?? shadow.state} />
                                    </dd>
                                </div>
                                <div>
                                    <dt className="text-xs text-muted-foreground">اسم قاعدة الظل</dt>
                                    <dd className="font-mono text-xs font-medium" dir="ltr">
                                        {shadow.database}
                                    </dd>
                                </div>
                                <div>
                                    <dt className="text-xs text-muted-foreground">آخر قطعة مطبّقة</dt>
                                    <dd className="font-medium">{shadow.applied_seq ? `#${shadow.applied_seq} · ${formatDateTime(shadow.applied_at)}` : '—'}</dd>
                                </div>
                                <div>
                                    <dt className="text-xs text-muted-foreground">قطع بانتظار التطبيق</dt>
                                    <dd className="font-medium">{shadow.waiting_pieces}</dd>
                                </div>
                            </dl>
                            {shadow.error && (
                                <div className="rounded-md border border-red-300 bg-red-50 p-3 text-sm text-red-800 dark:border-red-900 dark:bg-red-950 dark:text-red-300">
                                    <span className="font-medium">خطأ: </span>
                                    {shadow.error}
                                </div>
                            )}
                        </>
                    )}
                </div>
            )}

            <div className="space-y-3">
                <h3 className="flex items-center gap-2 text-sm font-medium">
                    <History className="size-4" />
                    الاستعادة
                </h3>

                {!hasDbCopy ? (
                    <p className="text-sm text-muted-foreground">لا تتوفر استعادة قبل وصول أول نسخة كاملة لقاعدة البيانات</p>
                ) : (
                    <form
                        className="flex flex-wrap items-end gap-4"
                        onSubmit={(e) => {
                            e.preventDefault();
                            post('app-instances.backup.restores.store', [], mode === 'latest' ? { mode } : { mode, target });
                        }}
                    >
                        <div className="space-y-1.5">
                            <Label className="text-xs text-muted-foreground">الحالة المطلوب الرجوع إليها</Label>
                            <div className="flex gap-4 text-sm">
                                <label className="flex items-center gap-1.5">
                                    <input type="radio" name="restore-mode" checked={mode === 'latest'} onChange={() => setMode('latest')} />
                                    آخر نسخة
                                </label>
                                <label className="flex items-center gap-1.5">
                                    <input type="radio" name="restore-mode" checked={mode === 'time'} onChange={() => setMode('time')} />
                                    وقت محدد
                                </label>
                            </div>
                        </div>

                        {mode === 'time' && (
                            <div className="space-y-1.5">
                                <Label htmlFor="restore-target" className="text-xs text-muted-foreground">
                                    الوقت (بتوقيت القاهرة)
                                </Label>
                                <Input
                                    id="restore-target"
                                    type="datetime-local"
                                    dir="ltr"
                                    className="w-56"
                                    min={windowFrom}
                                    max={windowTo}
                                    value={target}
                                    onChange={(e) => setTarget(e.target.value)}
                                    required
                                />
                            </div>
                        )}

                        <Button type="submit" variant="outline" disabled={sending || (mode === 'time' && target === '')}>
                            بناء ملف الاستعادة
                        </Button>
                    </form>
                )}

                {backup.restores.length > 0 && (
                    <Table>
                        <TableHeader>
                            <TableRow>
                                <TableHead className="text-start">الوقت المطلوب</TableHead>
                                <TableHead className="text-start">أُنشئ</TableHead>
                                <TableHead className="text-start">الحجم</TableHead>
                                <TableHead className="text-start">الحالة</TableHead>
                                <TableHead className="text-start">الإجراءات</TableHead>
                            </TableRow>
                        </TableHeader>
                        <TableBody>
                            {backup.restores.map((r) => (
                                <TableRow key={r.id}>
                                    <TableCell className="text-sm">{r.target_at ? formatDateTime(r.target_at) : 'آخر نسخة'}</TableCell>
                                    <TableCell className="text-sm">
                                        {formatDateTime(r.created_at)}
                                        {r.created_by && <span className="block text-xs text-muted-foreground">{r.created_by}</span>}
                                    </TableCell>
                                    <TableCell className="text-sm">{r.size ? formatBytes(r.size) : '—'}</TableCell>
                                    <TableCell className="text-sm">
                                        <StatusBadge status={r.status} label={RESTORE_STATUS_LABELS[r.status] ?? r.status} />
                                        {r.error && <span className="mt-1 block max-w-xs text-xs text-red-700 dark:text-red-400">{r.error}</span>}
                                    </TableCell>
                                    <TableCell>
                                        <div className="flex flex-wrap gap-2">
                                            {r.downloadable && (
                                                <Button asChild variant="ghost" size="sm">
                                                    <a href={route('app-instances.backup.restores.download', [instanceId, r.id])}>
                                                        <Download className="size-4" />
                                                        تنزيل
                                                    </a>
                                                </Button>
                                            )}
                                            {(r.status === 'ready' || r.status === 'sent') && (
                                                <Button
                                                    variant="destructive"
                                                    size="sm"
                                                    disabled={!hasAgent || sending || r.status === 'sent'}
                                                    onClick={() => {
                                                        setTypedName('');
                                                        setRestoreTarget(r);
                                                    }}
                                                >
                                                    <Undo2 className="size-4" />
                                                    استعادة إلى المتجر
                                                </Button>
                                            )}
                                        </div>
                                    </TableCell>
                                </TableRow>
                            ))}
                        </TableBody>
                    </Table>
                )}
            </div>

            <Dialog open={restoreTarget !== null} onOpenChange={(open) => !open && setRestoreTarget(null)}>
                <DialogContent dir="rtl">
                    <DialogHeader>
                        <DialogTitle className="text-start">استعادة قاعدة بيانات المتجر</DialogTitle>
                        <DialogDescription className="text-start">
                            تحذير: ستُستبدل قاعدة بيانات المتجر بالكامل بالحالة المحفوظة، وسيتوقف نظام نقاط البيع أثناء الاستعادة، وتُفقد أي بيانات أحدث من هذه الحالة. يحتفظ المتجر
                            بنسخة أمان من قاعدته الحالية قبل الاستبدال. للتأكيد اكتب اسم المتجر: <strong>{shopName}</strong>
                        </DialogDescription>
                    </DialogHeader>
                    <Input value={typedName} onChange={(e) => setTypedName(e.target.value)} placeholder="اسم المتجر" aria-label="اسم المتجر" autoComplete="off" />
                    <DialogFooter className="gap-2 sm:justify-start">
                        <Button
                            variant="destructive"
                            disabled={sending || typedName.trim() !== shopName.trim()}
                            onClick={() =>
                                restoreTarget &&
                                post('app-instances.backup.restores.send', [restoreTarget.id], { shop_name: typedName }, () => setRestoreTarget(null))
                            }
                        >
                            استعادة الآن
                        </Button>
                        <Button variant="outline" onClick={() => setRestoreTarget(null)}>
                            إلغاء
                        </Button>
                    </DialogFooter>
                </DialogContent>
            </Dialog>
        </>
    );
}
