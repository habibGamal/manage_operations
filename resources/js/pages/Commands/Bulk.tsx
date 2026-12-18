import { AgentBadge, CommandStatusBadge } from '@/components/agent/status-badges';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import AppLayout from '@/layouts/app-layout';
import { COMMAND_TYPE_LABELS, currentStep, deployProgress, formatDuration, isFinalStatus, mergeEvents, reduceSteps, stepLabel } from '@/lib/agent';
import { cn } from '@/lib/utils';
import type {
    AgentStatusPayload,
    AgentSummary,
    CommandEvent,
    CommandEventsPayload,
    CommandStatusPayload,
    CommandSummary,
    InstanceRef,
} from '@/types/agent';
import { Head, Link } from '@inertiajs/react';
import { useEcho } from '@laravel/echo-react';
import { useMemo, useState } from 'react';

interface Row {
    command: CommandSummary;
    instance: InstanceRef;
    agent: AgentSummary | null;
    events: CommandEvent[];
}

interface BulkProps {
    rows: Row[];
}

export default function Bulk({ rows: initialRows }: BulkProps) {
    const [rows, setRows] = useState<Row[]>(initialRows);
    const ids = useMemo(() => new Set(rows.map((r) => r.command.id)), [rows]);
    const instanceIds = useMemo(() => new Set(rows.map((r) => r.instance.id)), [rows]);

    // One private channel for every shop: the list-level `operations` channel.
    useEcho<CommandEventsPayload>(
        'operations',
        '.CommandEventsAppended',
        (payload) => {
            if (!ids.has(payload.command_id)) return;

            // log lines are not needed here, only steps and the final result
            const relevant = payload.events.filter((e) => e.type !== 'log');

            setRows((current) =>
                current.map((row) => (row.command.id === payload.command_id ? { ...row, events: mergeEvents(row.events, relevant) } : row)),
            );
        },
        [ids],
    );

    useEcho<CommandStatusPayload>(
        'operations',
        '.CommandStatusChanged',
        (payload) => {
            setRows((current) => current.map((row) => (row.command.id === payload.command.id ? { ...row, command: payload.command } : row)));
        },
        [],
    );

    useEcho<AgentStatusPayload>(
        'operations',
        '.AgentStatusUpdated',
        (payload) => {
            if (!instanceIds.has(payload.instance_id)) return;
            setRows((current) => current.map((row) => (row.instance.id === payload.instance_id ? { ...row, agent: payload.agent } : row)));
        },
        [instanceIds],
    );

    const done = rows.filter((r) => isFinalStatus(r.command.status)).length;
    const succeeded = rows.filter((r) => r.command.status === 'succeeded').length;
    const failed = rows.filter((r) => ['failed', 'rejected', 'expired'].includes(r.command.status)).length;

    return (
        <AppLayout
            breadcrumbs={[
                { title: 'إدارة النسخ', href: route('app-instances.index') },
                { title: 'تقدم التحديث', href: '#' },
            ]}
        >
            <Head title="تقدم التحديث" />

            <div dir="rtl" className="space-y-6 p-4">
                <div>
                    <h1 className="text-2xl font-bold tracking-tight">تقدم التحديث</h1>
                    <p className="text-sm text-muted-foreground">
                        اكتمل {done} من {rows.length}
                        {succeeded > 0 && ` · نجح ${succeeded}`}
                        {failed > 0 && ` · تعثّر ${failed}`}
                    </p>
                </div>

                <Card>
                    <CardHeader>
                        <CardTitle>المتاجر</CardTitle>
                        <CardDescription>تتحدث هذه القائمة مباشرةً دون الحاجة إلى إعادة تحميل الصفحة</CardDescription>
                    </CardHeader>
                    <CardContent>
                        <Table>
                            <TableHeader>
                                <TableRow>
                                    <TableHead className="text-start">المتجر</TableHead>
                                    <TableHead className="text-start">الوكيل</TableHead>
                                    <TableHead className="text-start">الحالة</TableHead>
                                    <TableHead className="text-start">الخطوة الحالية</TableHead>
                                    <TableHead className="w-56 text-start">التقدم</TableHead>
                                    <TableHead className="text-start">المدة</TableHead>
                                </TableRow>
                            </TableHeader>
                            <TableBody>
                                {rows.map((row) => (
                                    <ProgressRow key={row.command.id} row={row} />
                                ))}
                            </TableBody>
                        </Table>
                    </CardContent>
                </Card>
            </div>
        </AppLayout>
    );
}

function ProgressRow({ row }: { row: Row }) {
    const { command, instance, agent, events } = row;
    const steps = useMemo(() => reduceSteps(events), [events]);
    const step = currentStep(steps);
    const progress = command.type === 'deploy' ? deployProgress(steps, command.status) : command.status === 'succeeded' ? 100 : 0;
    const bad = ['failed', 'rejected', 'expired'].includes(command.status);

    return (
        <TableRow>
            <TableCell>
                <Link href={route('app-instances.commands.show', [instance.id, command.id])} className="font-medium hover:underline">
                    {instance.app_name}
                </Link>
                <div className="text-xs text-muted-foreground">{COMMAND_TYPE_LABELS[command.type] ?? command.type}</div>
            </TableCell>
            <TableCell>
                <AgentBadge agent={agent} />
            </TableCell>
            <TableCell>
                <CommandStatusBadge status={command.status} />
            </TableCell>
            <TableCell className="text-sm">
                {step && !isFinalStatus(command.status) ? stepLabel(step.key, step.label) : bad && command.message ? command.message : '—'}
            </TableCell>
            <TableCell>
                <div className="flex items-center gap-2">
                    <div className="h-2 flex-1 overflow-hidden rounded-full bg-muted">
                        <div
                            className={cn(
                                'h-full transition-all',
                                bad ? 'bg-red-500' : command.status === 'succeeded' ? 'bg-green-500' : 'bg-blue-500',
                            )}
                            style={{ width: `${progress}%` }}
                        />
                    </div>
                    <span dir="ltr" className="w-10 text-xs text-muted-foreground tabular-nums">
                        {progress}%
                    </span>
                </div>
            </TableCell>
            <TableCell className="text-sm text-muted-foreground">{formatDuration(command.duration_seconds)}</TableCell>
        </TableRow>
    );
}
