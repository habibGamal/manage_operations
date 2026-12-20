import { Button } from '@/components/ui/button';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { formatDateTime } from '@/lib/agent';
import { formatAgo, VERIFY_STATUS_CLASSES, VERIFY_STATUS_LABELS } from '@/lib/backup';
import type { BackupSummary, BackupVerificationSummary } from '@/types/agent';
import { router } from '@inertiajs/react';
import { ScanSearch } from 'lucide-react';
import { useState } from 'react';

interface Props {
    instanceId: number;
    backup: BackupSummary;
    hasAgent: boolean;
    nowMs: number;
}

const rows = (n: number | null) => (n === null ? 'غير موجود' : n.toLocaleString('ar-EG'));

/** Nightly comparison of the shop with its shadow database (agent-protocol 9.1). */
export function BackupVerifySection({ instanceId, backup, hasAgent, nowMs }: Props) {
    const [sending, setSending] = useState(false);
    const last = backup.verify?.last ?? null;
    const history = backup.verify?.history ?? [];
    const shadowOn = backup.shadow?.enabled ?? false;
    const canVerify = backup.enabled && hasAgent && shadowOn && !sending;

    const verifyNow = () => {
        setSending(true);
        router.post(route('app-instances.backup.verify', instanceId), {}, { preserveScroll: true, onFinish: () => setSending(false) });
    };

    return (
        <div className="space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-3">
                <h3 className="flex items-center gap-2 text-sm font-medium">
                    <ScanSearch className="size-4" />
                    فحص مطابقة قاعدة البيانات
                </h3>
                <Button variant="outline" size="sm" disabled={!canVerify} onClick={verifyNow}>
                    <ScanSearch className="size-4" />
                    فحص الآن
                </Button>
            </div>

            <p className="text-sm text-muted-foreground">
                يقارن الخادم كل ليلة بيانات قاعدة الظل ببيانات المتجر جدولًا جدولًا للتأكد من أن النسخة الاحتياطية مطابقة تمامًا.
                {!shadowOn && ' قاعدة الظل غير مفعّلة على الخادم، لذلك لا يمكن إجراء الفحص.'}
            </p>

            {last ? (
                <div className="space-y-2 rounded-md border p-3 text-sm">
                    <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
                        <span className={`font-medium ${VERIFY_STATUS_CLASSES[last.status]}`}>{VERIFY_STATUS_LABELS[last.status] ?? last.status}</span>
                        <span className="text-muted-foreground">
                            آخر فحص: {formatDateTime(last.checked_at ?? last.taken_at ?? last.created_at)} ({formatAgo(last.checked_at ?? last.taken_at ?? last.created_at, nowMs)})
                        </span>
                        <span className="text-muted-foreground">عدد الجداول: {last.tables_count}</span>
                    </div>
                    {last.error && <p className="text-red-700 dark:text-red-400">{last.error}</p>}
                    {last.differing.length > 0 && <DifferingTables check={last} />}
                </div>
            ) : (
                <p className="text-sm text-muted-foreground">لم يُجرَ أي فحص بعد</p>
            )}

            {history.length > 0 && (
                <div className="space-y-1.5">
                    <h4 className="text-xs font-medium text-muted-foreground">سجل الفحوصات خلال آخر 14 يومًا</h4>
                    <Table>
                        <TableHeader>
                            <TableRow>
                                <TableHead className="text-start">الوقت</TableHead>
                                <TableHead className="text-start">النتيجة</TableHead>
                                <TableHead className="text-start">الجداول المختلفة</TableHead>
                            </TableRow>
                        </TableHeader>
                        <TableBody>
                            {history.map((h) => (
                                <TableRow key={h.id}>
                                    <TableCell className="text-sm">{formatDateTime(h.checked_at ?? h.taken_at ?? h.created_at)}</TableCell>
                                    <TableCell className={`text-sm ${VERIFY_STATUS_CLASSES[h.status]}`}>{VERIFY_STATUS_LABELS[h.status] ?? h.status}</TableCell>
                                    <TableCell className="text-sm" dir="ltr">
                                        {h.differing.length > 0 ? h.differing.map((d) => d.table).join('، ') : '—'}
                                    </TableCell>
                                </TableRow>
                            ))}
                        </TableBody>
                    </Table>
                </div>
            )}
        </div>
    );
}

function DifferingTables({ check }: { check: BackupVerificationSummary }) {
    return (
        <div className="space-y-1">
            <p className="font-medium text-red-700 dark:text-red-400">الجداول المختلفة ({check.differing.length})</p>
            <Table>
                <TableHeader>
                    <TableRow>
                        <TableHead className="text-start">الجدول</TableHead>
                        <TableHead className="text-start">صفوف المتجر</TableHead>
                        <TableHead className="text-start">صفوف قاعدة الظل</TableHead>
                        <TableHead className="text-start">ملاحظة</TableHead>
                    </TableRow>
                </TableHeader>
                <TableBody>
                    {check.differing.map((d) => (
                        <TableRow key={d.table}>
                            <TableCell dir="ltr" className="text-start font-mono text-xs">
                                {d.table}
                            </TableCell>
                            <TableCell className="text-sm">{rows(d.shop_rows)}</TableCell>
                            <TableCell className="text-sm">{rows(d.shadow_rows)}</TableCell>
                            <TableCell className="text-sm text-muted-foreground">
                                {d.shop_rows === null || d.shadow_rows === null
                                    ? 'الجدول موجود في جهة واحدة فقط'
                                    : d.shop_rows === d.shadow_rows
                                      ? 'عدد الصفوف متساوٍ والمحتوى مختلف'
                                      : 'عدد الصفوف مختلف'}
                            </TableCell>
                        </TableRow>
                    ))}
                </TableBody>
            </Table>
        </div>
    );
}
