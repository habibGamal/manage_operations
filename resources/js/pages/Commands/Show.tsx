import { CommandStatusBadge } from '@/components/agent/status-badges';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { useNow } from '@/hooks/use-now';
import AppLayout from '@/layouts/app-layout';
import {
    COMMAND_TYPE_LABELS,
    commandElapsedSeconds,
    currentStep,
    formatClock,
    formatDateTime,
    formatDuration,
    isFinalStatus,
    isHeartbeatStale,
    issuerText,
    lastSeqOf,
    mergeEvents,
    reduceSteps,
    stepLabel,
    type Step,
} from '@/lib/agent';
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
import { useConnectionStatus, useEcho } from '@laravel/echo-react';
import axios from 'axios';
import { AlertTriangle, ArrowRight, CheckCircle2, Circle, Loader2, MinusCircle, WifiOff, XCircle } from 'lucide-react';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

const RED_ALERT = 'border-red-300 bg-red-50 text-red-900 dark:border-red-900 dark:bg-red-950 dark:text-red-200';

interface ShowProps {
    instance: InstanceRef;
    agent: AgentSummary | null;
    command: CommandSummary;
    events: CommandEvent[];
    truncated: boolean;
    server_time: string;
}

export default function Show(props: ShowProps) {
    const { instance, truncated } = props;
    const now = useNow(1000, props.server_time);

    const [command, setCommand] = useState<CommandSummary>(props.command);
    const [agent, setAgent] = useState<AgentSummary | null>(props.agent);
    const [events, setEvents] = useState<CommandEvent[]>(props.events);

    const eventsRef = useRef(events);
    eventsRef.current = events;
    const catchingUp = useRef(false);

    const catchUp = useCallback(async () => {
        if (catchingUp.current) return;
        catchingUp.current = true;

        try {
            const { data } = await axios.get<{ events: CommandEvent[]; command: CommandSummary }>(
                route('app-instances.commands.events', [instance.id, props.command.id]),
                { params: { after: lastSeqOf(eventsRef.current) } },
            );

            setEvents((current) => mergeEvents(current, data.events));
            setCommand(data.command);
        } catch {
            // the next live message or poll will try again
        } finally {
            catchingUp.current = false;
        }
    }, [instance.id, props.command.id]);

    const channel = `instances.${instance.id}`;

    useEcho<CommandEventsPayload>(
        channel,
        '.CommandEventsAppended',
        (payload) => {
            if (payload.command_id !== props.command.id) return;

            const known = lastSeqOf(eventsRef.current);
            const first = payload.events[0]?.seq ?? 0;

            setEvents((current) => mergeEvents(current, payload.events));

            if (first > known + 1) void catchUp(); // a message was missed: fetch the gap
        },
        [props.command.id, catchUp],
    );

    useEcho<CommandStatusPayload>(
        channel,
        '.CommandStatusChanged',
        (payload) => {
            if (payload.command.id === props.command.id) setCommand(payload.command);
        },
        [props.command.id],
    );

    useEcho<AgentStatusPayload>(channel, '.AgentStatusUpdated', (payload) => setAgent(payload.agent), []);

    // After a websocket reconnect, or while it is down, fall back to polling the gap.
    const connection = useConnectionStatus();
    const final = isFinalStatus(command.status);

    useEffect(() => {
        if (connection === 'connected') void catchUp();
    }, [connection, catchUp]);

    useEffect(() => {
        if (final || connection === 'connected') return;

        const id = setInterval(() => void catchUp(), 3000);

        return () => clearInterval(id);
    }, [final, connection, catchUp]);

    const steps = useMemo(() => reduceSteps(events), [events]);
    const logs = useMemo(() => events.filter((e) => e.type === 'log'), [events]);
    const active = currentStep(steps);

    const elapsed = commandElapsedSeconds(command, now);
    const stale = command.status === 'running' && isHeartbeatStale(agent, now);

    const crumbs = [
        { title: 'المتاجر', href: route('app-instances.index') },
        { title: instance.app_name, href: route('app-instances.show', instance.id) },
        { title: COMMAND_TYPE_LABELS[command.type] ?? command.type, href: '#' },
    ];

    return (
        <AppLayout breadcrumbs={crumbs}>
            <Head title={`${COMMAND_TYPE_LABELS[command.type] ?? command.type} - ${instance.app_name}`} />

            <div className="space-y-6">
                <div className="flex flex-wrap items-center justify-between gap-3">
                    <div className="space-y-1">
                        <div className="flex flex-wrap items-center gap-3">
                            <h1 className="text-2xl font-semibold">
                                {COMMAND_TYPE_LABELS[command.type] ?? command.type} — {instance.app_name}
                            </h1>
                            <CommandStatusBadge status={command.status} />
                        </div>
                        <p className="text-sm text-muted-foreground">
                            {waitingText(command)}
                            {issuerText(command) ? ` · بطلب ${command.issued_by_label ? '' : 'من '}${issuerText(command)}` : ''}
                            {` · ${formatDateTime(command.issued_at)}`}
                        </p>
                    </div>

                    <div className="flex items-center gap-3">
                        <div className="text-center">
                            <div className="text-xs text-muted-foreground">{final ? 'المدة' : 'الزمن المنقضي'}</div>
                            <div dir="ltr" className="font-mono text-2xl tabular-nums">
                                {formatClock(elapsed)}
                            </div>
                        </div>
                        <Button variant="outline" asChild>
                            <Link href={route('app-instances.show', instance.id)}>
                                <ArrowRight className="size-4" />
                                صفحة المتجر
                            </Link>
                        </Button>
                    </div>
                </div>

                {stale && (
                    <Alert className={RED_ALERT}>
                        <WifiOff className="size-4" />
                        <AlertTitle>انقطع الاتصال</AlertTitle>
                        <AlertDescription>المتجر غير متصل الآن، والتحديث مستمر على جهاز المتجر</AlertDescription>
                    </Alert>
                )}

                {connection !== 'connected' && !final && (
                    <Alert>
                        <AlertTriangle className="size-4" />
                        <AlertDescription>الاتصال المباشر بالخادم غير متاح حاليًا، تُحدَّث الصفحة تلقائيًا كل بضع ثوانٍ.</AlertDescription>
                    </Alert>
                )}

                <ResultBox command={command} steps={steps} />

                <div className="grid gap-6 lg:grid-cols-3">
                    <Card className="lg:col-span-1">
                        <CardHeader>
                            <CardTitle>الخطوات</CardTitle>
                            <CardDescription>
                                {active && !final ? `الآن: ${stepLabel(active.key, active.label)}` : 'تسلسل تنفيذ الأمر'}
                            </CardDescription>
                        </CardHeader>
                        <CardContent>
                            <StepList steps={steps} command={command} />
                        </CardContent>
                    </Card>

                    <Card className="lg:col-span-2">
                        <CardHeader>
                            <CardTitle>المخرجات</CardTitle>
                            <CardDescription>
                                {logs.length} سطرًا{truncated ? ' (عُرض آخر الأحداث فقط)' : ''}
                            </CardDescription>
                        </CardHeader>
                        <CardContent>
                            <Terminal logs={logs} running={!final} />
                        </CardContent>
                    </Card>
                </div>
            </div>
        </AppLayout>
    );
}

function waitingText(command: CommandSummary): string {
    switch (command.status) {
        case 'queued':
            return 'بانتظار اتصال المتجر';
        case 'delivered':
            return 'تم الاستلام، بانتظار بدء التنفيذ';
        case 'running':
            return 'التنفيذ جارٍ على جهاز المتجر';
        case 'expired':
            return 'لم يتصل المتجر خلال المهلة المحددة';
        default:
            return COMMAND_STATUS_TEXT[command.status] ?? '';
    }
}

const COMMAND_STATUS_TEXT: Record<string, string> = {
    succeeded: 'اكتمل التنفيذ',
    failed: 'توقف التنفيذ بسبب خطأ',
    rejected: 'رفض المتجر الأمر',
};

function StepList({ steps, command }: { steps: Step[]; command: CommandSummary }) {
    if (steps.length === 0) {
        return (
            <p className="flex items-center gap-2 text-sm text-muted-foreground">
                {!isFinalStatus(command.status) && <Loader2 className="size-4 animate-spin" />}
                {command.status === 'queued' ? 'بانتظار اتصال المتجر' : command.status === 'delivered' ? 'تم الاستلام' : 'لا توجد خطوات'}
            </p>
        );
    }

    return (
        <ol className="space-y-3">
            {steps.map((step) => (
                <li key={step.key} className="flex items-start gap-3">
                    <StepIcon status={step.status} />
                    <div className="min-w-0 flex-1">
                        <div
                            className={cn(
                                'text-sm font-medium',
                                step.status === 'failed' && 'text-red-600',
                                step.status === 'skipped' && 'text-muted-foreground',
                            )}
                        >
                            {stepLabel(step.key, step.label)}
                        </div>
                        <div className="text-xs text-muted-foreground">{stepCaption(step)}</div>
                    </div>
                </li>
            ))}
        </ol>
    );
}

function stepCaption(step: Step): string {
    if (step.status === 'skipped') return 'تم التخطي';
    if (step.status === 'started') return 'قيد التنفيذ';

    const seconds = step.startedAt && step.endedAt ? (new Date(step.endedAt).getTime() - new Date(step.startedAt).getTime()) / 1000 : null;
    const label = step.status === 'done' ? 'اكتملت' : 'فشلت';

    return seconds === null ? label : `${label} خلال ${formatDuration(seconds)}`;
}

function StepIcon({ status }: { status: Step['status'] }) {
    switch (status) {
        case 'done':
            return <CheckCircle2 className="mt-0.5 size-5 shrink-0 text-green-600" />;
        case 'failed':
            return <XCircle className="mt-0.5 size-5 shrink-0 text-red-600" />;
        case 'skipped':
            return <MinusCircle className="mt-0.5 size-5 shrink-0 text-muted-foreground" />;
        case 'started':
            return <Loader2 className="mt-0.5 size-5 shrink-0 animate-spin text-blue-600" />;
        default:
            return <Circle className="mt-0.5 size-5 shrink-0 text-muted-foreground" />;
    }
}

function ResultBox({ command, steps }: { command: CommandSummary; steps: Step[] }) {
    if (command.status === 'succeeded') {
        return (
            <Alert className="border-green-300 bg-green-50 text-green-900 dark:border-green-900 dark:bg-green-950 dark:text-green-200">
                <CheckCircle2 className="size-4" />
                <AlertTitle>تم التنفيذ بنجاح</AlertTitle>
                <AlertDescription>
                    <span>المدة: {formatDuration(command.duration_seconds)}</span>
                    {command.pos_version_before || command.pos_version_after ? (
                        <span dir="ltr" className="font-mono">
                            {' '}
                            {command.pos_version_before ?? '—'} → {command.pos_version_after ?? '—'}
                        </span>
                    ) : null}
                </AlertDescription>
            </Alert>
        );
    }

    if (command.status === 'failed' || command.status === 'rejected') {
        const failed = steps.find((s) => s.status === 'failed');

        return (
            <Alert className={RED_ALERT}>
                <XCircle className="size-4" />
                <AlertTitle>
                    {command.status === 'rejected'
                        ? 'رفض المتجر تنفيذ الأمر'
                        : failed
                          ? `فشلت الخطوة: ${stepLabel(failed.key, failed.label)}`
                          : 'فشل التنفيذ'}
                </AlertTitle>
                <AlertDescription className="space-y-2">
                    {command.message && <p>{command.message}</p>}
                    {command.exit_code !== null && command.exit_code !== 0 && (
                        <p>
                            رمز الخروج: <span dir="ltr">{command.exit_code}</span>
                        </p>
                    )}
                    {failed && failed.lines.length > 0 && (
                        <div>
                            <p className="mb-1 font-medium">آخر {failed.lines.length} سطرًا من الخطوة:</p>
                            <pre
                                dir="ltr"
                                className="max-h-72 overflow-auto rounded-md bg-red-950 p-3 text-start font-mono text-xs leading-relaxed whitespace-pre-wrap text-red-100"
                            >
                                {failed.lines.map((l) => l.line).join('\n')}
                            </pre>
                        </div>
                    )}
                </AlertDescription>
            </Alert>
        );
    }

    if (command.status === 'expired') {
        return (
            <Alert>
                <AlertTriangle className="size-4" />
                <AlertTitle>انتهت مهلة الأمر</AlertTitle>
                <AlertDescription>لم يستلم المتجر الأمر خلال المهلة. تأكد من اتصال المتجر ثم أعد المحاولة.</AlertDescription>
            </Alert>
        );
    }

    return null;
}

const STREAM_CLASSES: Record<string, string> = {
    stderr: 'text-red-300',
    agent: 'text-cyan-300',
    stdout: 'text-zinc-100',
};

function Terminal({ logs, running }: { logs: CommandEvent[]; running: boolean }) {
    const box = useRef<HTMLDivElement>(null);
    const stick = useRef(true);

    const onScroll = () => {
        const el = box.current;
        if (!el) return;
        stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 40;
    };

    useEffect(() => {
        const el = box.current;
        if (el && stick.current) el.scrollTop = el.scrollHeight;
    }, [logs.length]);

    return (
        <div
            ref={box}
            onScroll={onScroll}
            dir="ltr"
            className="h-[28rem] overflow-auto rounded-lg bg-zinc-950 p-3 text-left font-mono text-xs leading-5"
        >
            {logs.length === 0 ? (
                <div className="text-zinc-500">{running ? 'بانتظار المخرجات…' : 'لا توجد مخرجات'}</div>
            ) : (
                logs.map((e) => (
                    <div
                        key={e.seq}
                        className={cn('break-words whitespace-pre-wrap', STREAM_CLASSES[String(e.data.stream)] ?? STREAM_CLASSES.stdout)}
                    >
                        {String(e.data.line ?? '')}
                    </div>
                ))
            )}
            {running && logs.length > 0 && <div className="animate-pulse text-zinc-500">▍</div>}
        </div>
    );
}
