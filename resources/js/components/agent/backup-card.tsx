import { BackupAlerts } from '@/components/agent/backup-alerts';
import { BackupChart } from '@/components/agent/backup-chart';
import { BackupFullSection } from '@/components/agent/backup-full-section';
import { HealthDot } from '@/components/agent/backup-indicator';
import { BackupVerifySection } from '@/components/agent/backup-verify-section';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Label } from '@/components/ui/label';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { formatDateTime } from '@/lib/agent';
import {
    BACKUP_INTERVALS,
    BACKUP_STATE_LABELS,
    backupShortText,
    formatAgo,
    formatBytes,
    formatAgoMinutes,
    formatSpeed,
    HEALTH_TEXT_CLASSES,
    INTERVAL_LABELS,
    lastPieceAt,
    lastPieceSeq,
} from '@/lib/backup';
import type { BackupPieceSummary, BackupSummary } from '@/types/agent';
import { router } from '@inertiajs/react';
import { DatabaseBackup, RotateCcw, TriangleAlert } from 'lucide-react';
import { useState } from 'react';

interface BackupCardProps {
    instanceId: number;
    shopName: string;
    backup: BackupSummary;
    pieces: BackupPieceSummary[];
    chartPieces: BackupPieceSummary[];
    nowMs: number;
    hasAgent: boolean;
}

type Confirm = 'enable' | 'disable' | 'restart' | null;

export function BackupCard({ instanceId, shopName, backup, pieces, chartPieces, nowMs, hasAgent }: BackupCardProps) {
    const [interval, setIntervalMinutes] = useState<number>(backup.interval_minutes);
    const [confirm, setConfirm] = useState<Confirm>(null);
    const [sending, setSending] = useState(false);

    const post = (name: string, data: Record<string, string | number> = {}) => {
        setSending(true);
        router.post(route(name, instanceId), data, {
            preserveScroll: true,
            onFinish: () => {
                setSending(false);
                setConfirm(null);
            },
        });
    };

    const seq = lastPieceSeq(backup);
    const at = lastPieceAt(backup);
    const needsRestart = backup.enabled && backup.state === 'needs_restart';
    const canBackupNow = backup.enabled && backup.state === 'active' && hasAgent;

    return (
        <Card>
            <CardHeader>
                <div className="flex flex-wrap items-center justify-between gap-3">
                    <div>
                        <CardTitle className="flex items-center gap-2">
                            <DatabaseBackup className="size-5" />
                            النسخ الاحتياطي السحابي
                        </CardTitle>
                        <CardDescription>رفع مستمر لسجلات قاعدة بيانات المتجر إلى الخادم لإمكانية الاستعادة عند الحاجة</CardDescription>
                    </div>

                    <div className="flex items-center gap-3">
                        <Label htmlFor="backup-switch" className="text-sm">
                            {backup.enabled ? 'مفعّل' : 'متوقف'}
                        </Label>
                        <Switch
                            id="backup-switch"
                            dir="ltr"
                            checked={backup.enabled}
                            disabled={!hasAgent || sending}
                            onCheckedChange={(checked) => setConfirm(checked ? 'enable' : 'disable')}
                            aria-label="النسخ الاحتياطي السحابي"
                        />
                    </div>
                </div>
            </CardHeader>

            <CardContent className="space-y-6">
                <BackupAlerts alerts={backup.alerts ?? []} nowMs={nowMs} />

                <div className="flex flex-wrap items-end gap-6">
                    <div className="space-y-1.5">
                        <Label className="text-xs text-muted-foreground">تكرار النسخ</Label>
                        <Select value={String(interval)} onValueChange={(v) => setIntervalMinutes(Number(v))} disabled={backup.enabled || !hasAgent}>
                            <SelectTrigger className="w-44" dir="rtl">
                                <SelectValue />
                            </SelectTrigger>
                            <SelectContent dir="rtl">
                                {BACKUP_INTERVALS.map((m) => (
                                    <SelectItem key={m} value={String(m)}>
                                        {INTERVAL_LABELS[m]}
                                    </SelectItem>
                                ))}
                            </SelectContent>
                        </Select>
                        {backup.enabled && <p className="text-xs text-muted-foreground">لتغيير التكرار أوقف النسخ ثم فعّله من جديد</p>}
                    </div>

                    <div className="flex items-center gap-2 pb-1.5">
                        <HealthDot health={backup.health} pulse={Boolean(backup.current_upload)} className="size-3.5" />
                        <span className={`font-medium ${HEALTH_TEXT_CLASSES[backup.health]}`}>{backupShortText(backup, nowMs)}</span>
                    </div>

                    <div className="ms-auto flex flex-wrap gap-2">
                        {needsRestart && (
                            <Button variant="destructive" disabled={sending || !backup.agent_online} onClick={() => setConfirm('restart')}>
                                <RotateCcw className="size-4" />
                                إعادة تشغيل قاعدة البيانات الآن
                            </Button>
                        )}
                        <Button variant="outline" disabled={!canBackupNow || sending} onClick={() => post('app-instances.backup.now')}>
                            <DatabaseBackup className="size-4" />
                            نسخ الآن
                        </Button>
                    </div>
                </div>

                {needsRestart && (
                    <div className="flex items-start gap-2 rounded-md border border-amber-300 bg-amber-50 p-3 text-sm text-amber-900 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-200">
                        <TriangleAlert className="mt-0.5 size-4 shrink-0" />
                        <p>
                            يلزم إعادة تشغيل قاعدة بيانات المتجر مرة واحدة لتفعيل سجل التغييرات. ستتم الإعادة تلقائيًا عند التحديث القادم، أو يمكنك تنفيذها الآن، وسيتوقف
                            نظام نقاط البيع لبضع ثوانٍ.
                        </p>
                    </div>
                )}

                <dl className="grid grid-cols-2 gap-4 text-sm md:grid-cols-3 lg:grid-cols-5">
                    <Item label="حالة النسخ في المتجر" value={backup.state ? (BACKUP_STATE_LABELS[backup.state] ?? backup.state) : null} />
                    <Item label="آخر نسخة مؤكدة" value={seq ? `#${seq} ${formatAgo(at, nowMs)}` : null} />
                    <Item
                        label="نسخ بانتظار الرفع"
                        value={
                            backup.waiting_pieces > 0
                                ? `${backup.waiting_pieces} (الأقدم ${formatAgoMinutes(backup.oldest_waiting_minutes)})`
                                : '0'
                        }
                    />
                    <Item label="مساحة سجلات القاعدة في المتجر" value={backup.binlog_disk_mb !== null ? formatBytes(backup.binlog_disk_mb * 1048576) : null} />
                    <Item label="ملف السجل الحالي" value={backup.binlog_file} ltr />
                </dl>

                {backup.current_upload && (
                    <div className="space-y-1.5">
                        <div className="flex items-center justify-between text-sm">
                            <span>جارٍ رفع النسخة #{backup.current_upload.seq}</span>
                            <span className="text-muted-foreground">
                                {backup.current_upload.percent}٪ · {formatSpeed(backup.current_upload.kbps)}
                            </span>
                        </div>
                        <div
                            className="h-2 overflow-hidden rounded-full bg-muted"
                            role="progressbar"
                            aria-valuenow={backup.current_upload.percent}
                            aria-valuemin={0}
                            aria-valuemax={100}
                        >
                            <div className="h-full rounded-full bg-blue-600 transition-all duration-500" style={{ width: `${backup.current_upload.percent}%` }} />
                        </div>
                    </div>
                )}

                {backup.last_error && (
                    <div className="rounded-md border border-red-300 bg-red-50 p-3 text-sm text-red-800 dark:border-red-900 dark:bg-red-950 dark:text-red-300">
                        <span className="font-medium">آخر خطأ: </span>
                        {backup.last_error}
                    </div>
                )}

                <BackupFullSection instanceId={instanceId} shopName={shopName} backup={backup} hasAgent={hasAgent} />

                <BackupVerifySection instanceId={instanceId} backup={backup} hasAgent={hasAgent} nowMs={nowMs} />

                <div className="space-y-2">
                    <h3 className="text-sm font-medium">أحجام النسخ خلال آخر 24 ساعة</h3>
                    <BackupChart pieces={chartPieces} nowMs={nowMs} intervalMinutes={backup.interval_minutes} enabled={backup.enabled} />
                </div>

                <div className="space-y-2">
                    <h3 className="text-sm font-medium">سجل النسخ المستلمة (آخر 50)</h3>
                    {pieces.length === 0 ? (
                        <p className="text-sm text-muted-foreground">لم تُستلم أي نسخة بعد</p>
                    ) : (
                        <Table>
                            <TableHeader>
                                <TableRow>
                                    <TableHead className="text-start">الرقم</TableHead>
                                    <TableHead className="text-start">الملف</TableHead>
                                    <TableHead className="text-start">نطاق GTID</TableHead>
                                    <TableHead className="text-start">الحجم الأصلي</TableHead>
                                    <TableHead className="text-start">الحجم المضغوط</TableHead>
                                    <TableHead className="text-start">البصمة</TableHead>
                                    <TableHead className="text-start">وقت الاستلام</TableHead>
                                </TableRow>
                            </TableHeader>
                            <TableBody>
                                {pieces.map((p) => (
                                    <TableRow key={p.id}>
                                        <TableCell className="font-medium">#{p.seq}</TableCell>
                                        <TableCell dir="ltr" className="text-start font-mono text-xs">
                                            {p.binlog_file}
                                        </TableCell>
                                        <TableCell dir="ltr" className="text-start font-mono text-xs">
                                            {p.gtid_from || '—'} → {p.gtid_to || '—'}
                                        </TableCell>
                                        <TableCell className="text-sm">{formatBytes(p.raw_size)}</TableCell>
                                        <TableCell className="text-sm">{formatBytes(p.size)}</TableCell>
                                        <TableCell dir="ltr" className="text-start font-mono text-xs" title={p.sha256}>
                                            {p.sha256.slice(0, 8)}
                                        </TableCell>
                                        <TableCell className="text-sm">{formatDateTime(p.received_at)}</TableCell>
                                    </TableRow>
                                ))}
                            </TableBody>
                        </Table>
                    )}
                </div>
            </CardContent>

            <Dialog open={confirm !== null} onOpenChange={(open) => !open && setConfirm(null)}>
                <DialogContent dir="rtl">
                    {confirm === 'enable' && (
                        <>
                            <DialogHeader>
                                <DialogTitle className="text-start">تفعيل النسخ الاحتياطي السحابي</DialogTitle>
                                <DialogDescription className="text-start">
                                    سيبدأ المتجر برفع نسخة كل {INTERVAL_LABELS[interval].replace('كل ', '')} تقريبًا. إن لم يكن سجل التغييرات مفعّلًا في قاعدة البيانات فستظهر حالة
                                    «بانتظار إعادة تشغيل قاعدة البيانات»، وتتم الإعادة عند التحديث القادم أو بالزر المخصص.
                                </DialogDescription>
                            </DialogHeader>
                            <DialogFooter className="gap-2 sm:justify-start">
                                <Button disabled={sending} onClick={() => post('app-instances.backup.enable', { interval_minutes: interval })}>
                                    تفعيل
                                </Button>
                                <Button variant="outline" onClick={() => setConfirm(null)}>
                                    إلغاء
                                </Button>
                            </DialogFooter>
                        </>
                    )}
                    {confirm === 'disable' && (
                        <>
                            <DialogHeader>
                                <DialogTitle className="text-start">إيقاف النسخ الاحتياطي السحابي</DialogTitle>
                                <DialogDescription className="text-start">
                                    سيتوقف رفع النسخ الاحتياطية من هذا المتجر. تبقى النسخ المستلمة سابقًا محفوظة على الخادم. هل تريد المتابعة؟
                                </DialogDescription>
                            </DialogHeader>
                            <DialogFooter className="gap-2 sm:justify-start">
                                <Button variant="destructive" disabled={sending} onClick={() => post('app-instances.backup.disable')}>
                                    إيقاف النسخ
                                </Button>
                                <Button variant="outline" onClick={() => setConfirm(null)}>
                                    إلغاء
                                </Button>
                            </DialogFooter>
                        </>
                    )}
                    {confirm === 'restart' && (
                        <>
                            <DialogHeader>
                                <DialogTitle className="text-start">إعادة تشغيل قاعدة البيانات الآن</DialogTitle>
                                <DialogDescription className="text-start">
                                    تحذير: سيتوقف نظام نقاط البيع في المتجر لبضع ثوانٍ أثناء إعادة تشغيل قاعدة البيانات. يُفضَّل تنفيذ ذلك في وقت لا توجد فيه عمليات بيع جارية. هل
                                    تريد المتابعة؟
                                </DialogDescription>
                            </DialogHeader>
                            <DialogFooter className="gap-2 sm:justify-start">
                                <Button variant="destructive" disabled={sending} onClick={() => post('app-instances.backup.apply-config')}>
                                    نعم، أعد التشغيل الآن
                                </Button>
                                <Button variant="outline" onClick={() => setConfirm(null)}>
                                    إلغاء
                                </Button>
                            </DialogFooter>
                        </>
                    )}
                </DialogContent>
            </Dialog>
        </Card>
    );
}

function Item({ label, value, ltr }: { label: string; value: string | null | undefined; ltr?: boolean }) {
    return (
        <div>
            <dt className="text-xs text-muted-foreground">{label}</dt>
            <dd className="font-medium" dir={ltr ? 'ltr' : undefined}>
                {value || '—'}
            </dd>
        </div>
    );
}
