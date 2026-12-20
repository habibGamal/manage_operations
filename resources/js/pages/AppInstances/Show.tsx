import { BackupCard } from '@/components/agent/backup-card';
import { AgentBadge, CommandStatusBadge } from '@/components/agent/status-badges';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { useNow } from '@/hooks/use-now';
import AppLayout from '@/layouts/app-layout';
import { COMMAND_TYPE_LABELS, formatDateTime, formatDiskFree, formatDuration, isFinalStatus, issuerText } from '@/lib/agent';
import { shopHealth, TONE_BG, TONE_TEXT } from '@/lib/fleet';
import { cn } from '@/lib/utils';
import type {
    AgentStatusPayload,
    AgentSummary,
    BackupPieceSummary,
    BackupStatusPayload,
    BackupSummary,
    CommandStatusPayload,
    CommandSummary,
} from '@/types/agent';
import { Head, Link, router } from '@inertiajs/react';
import { useEcho } from '@laravel/echo-react';
import { Activity, RefreshCw } from 'lucide-react';
import { useState } from 'react';

interface ShowProps {
    instance: {
        id: number;
        app_id: string;
        app_name: string;
        external_url: string;
        last_deploy_formatted: string;
    };
    agent: AgentSummary | null;
    backup: BackupSummary;
    pieces: BackupPieceSummary[];
    chart_pieces: BackupPieceSummary[];
    server_time: string;
    commands: CommandSummary[];
}

const LEDGER_LIMIT = 50;
const CHART_LIMIT = 300;

const STATE_LABELS: Record<string, string> = { idle: 'خامل', busy: 'مشغول' };

export default function Show(props: ShowProps) {
    const { instance } = props;
    const [agent, setAgent] = useState<AgentSummary | null>(props.agent);
    const [commands, setCommands] = useState<CommandSummary[]>(props.commands);
    const [sending, setSending] = useState(false);
    const [backup, setBackup] = useState<BackupSummary>(props.backup);
    const [pieces, setPieces] = useState<BackupPieceSummary[]>(props.pieces);
    const [chartPieces, setChartPieces] = useState<BackupPieceSummary[]>(props.chart_pieces);
    const now = useNow(5000, props.server_time);

    const channel = `instances.${instance.id}`;

    useEcho<AgentStatusPayload>(channel, '.AgentStatusUpdated', (payload) => setAgent(payload.agent), []);

    useEcho<BackupStatusPayload>(
        channel,
        '.BackupStatusUpdated',
        (payload) => {
            setBackup(payload.backup);

            const piece = payload.backup.latest_piece;
            if (!piece) return;

            setPieces((current) => (current.some((p) => p.id === piece.id) ? current : [piece, ...current].slice(0, LEDGER_LIMIT)));
            setChartPieces((current) => (current.some((p) => p.id === piece.id) ? current : [...current, piece].slice(-CHART_LIMIT)));
        },
        [],
    );

    useEcho<CommandStatusPayload>(
        channel,
        '.CommandStatusChanged',
        ({ command }) => {
            setCommands((current) => {
                const exists = current.some((c) => c.id === command.id);
                const next = exists
                    ? current.map((c) => (c.id === command.id ? { ...c, ...command, issued_by: command.issued_by ?? c.issued_by, issued_by_label: command.issued_by_label ?? c.issued_by_label } : c))
                    : [command, ...current];

                return next.sort((a, b) => (b.issued_at ?? '').localeCompare(a.issued_at ?? ''));
            });
        },
        [],
    );

    const send = (type: 'deploy' | 'ping') => {
        setSending(true);
        router.post(route('app-instances.agent-commands.store', instance.id), { type }, { onFinish: () => setSending(false) });
    };

    const health = shopHealth({ is_active: true, agent, backup });

    const busy = commands.some((c) => c.type === 'deploy' && !isFinalStatus(c.status));

    return (
        <AppLayout
            breadcrumbs={[
                { title: 'المتاجر', href: route('app-instances.index') },
                { title: instance.app_name, href: '#' },
            ]}
        >
            <Head title={instance.app_name} />

            <div className="space-y-6">
                <header className="flex flex-wrap items-start justify-between gap-4">
                    <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-3">
                            <span aria-hidden className={cn('size-3 rounded-[3px]', TONE_BG[health.tone])} />
                            <h1 className="text-2xl font-semibold">{instance.app_name}</h1>
                            <span className={cn('text-sm', TONE_TEXT[health.tone])}>{health.label}</span>
                        </div>
                        <p className="mt-1 flex flex-wrap gap-x-4 text-muted-foreground">
                            <span className="data">{instance.app_id}</span>
                            <a
                                href={instance.external_url}
                                target="_blank"
                                rel="noopener noreferrer"
                                className="data hover:text-signal hover:underline"
                            >
                                {instance.external_url}
                            </a>
                        </p>
                    </div>

                    <div className="flex flex-wrap gap-2">
                        <Button variant="outline" onClick={() => send('ping')} disabled={!agent || sending}>
                            <Activity />
                            اختبار الاتصال
                        </Button>
                        <Button onClick={() => send('deploy')} disabled={!agent || sending}>
                            <RefreshCw />
                            {busy ? 'متابعة التحديث' : 'تحديث الآن'}
                        </Button>
                    </div>
                </header>

                <section aria-labelledby="agent-heading" className="rounded-lg border bg-card">
                    <div className="flex items-center justify-between gap-3 border-b px-5 py-3">
                        <h2 id="agent-heading" className="font-semibold">
                            وكيل المتجر
                        </h2>
                        <AgentBadge agent={agent} />
                    </div>
                    {agent ? (
                        <dl className="grid grid-cols-2 divide-border sm:grid-cols-3 lg:grid-cols-6 lg:divide-x">
                            <Item label="إصدار النظام" value={agent.pos_version} ltr />
                            <Item label="إصدار الوكيل" value={agent.agent_version} ltr />
                            <Item label="آخر نبضة اتصال" value={formatDateTime(agent.last_heartbeat_at)} />
                            <Item label="المساحة الحرة" value={formatDiskFree(agent.disk_free_mb)} />
                            <Item
                                label="قاعدة البيانات"
                                value={agent.mariadb ? (agent.mariadb === 'up' ? 'تعمل' : 'متوقفة') : null}
                                danger={agent.mariadb === 'down'}
                            />
                            <Item label="حالة الوكيل" value={agent.state ? STATE_LABELS[agent.state] : null} />
                        </dl>
                    ) : (
                        <p className="px-5 py-4 text-sm text-muted-foreground">
                            لم يُثبَّت الوكيل على هذا المتجر بعد. يُثبَّت تلقائيًا عند أول تحديث بالطريقة القديمة، ثم تظهر بياناته هنا.
                        </p>
                    )}
                </section>

                <BackupCard
                    instanceId={instance.id}
                    shopName={instance.app_name}
                    backup={backup}
                    pieces={pieces}
                    chartPieces={chartPieces}
                    nowMs={now}
                    hasAgent={agent !== null}
                />

                <Card>
                    <CardHeader>
                        <CardTitle>سجل التحديثات</CardTitle>
                        <CardDescription>آخر الأوامر المرسلة إلى هذا المتجر، الأحدث أولًا</CardDescription>
                    </CardHeader>
                    <CardContent>
                        {commands.length === 0 ? (
                            <p className="text-sm text-muted-foreground">لا توجد أوامر بعد</p>
                        ) : (
                            <Table>
                                <TableHeader>
                                    <TableRow>
                                        <TableHead className="text-start">الأمر</TableHead>
                                        <TableHead className="text-start">الحالة</TableHead>
                                        <TableHead className="text-start">بواسطة</TableHead>
                                        <TableHead className="text-start">بدأ في</TableHead>
                                        <TableHead className="text-start">المدة</TableHead>
                                        <TableHead className="text-start">الإصدار</TableHead>
                                    </TableRow>
                                </TableHeader>
                                <TableBody>
                                    {commands.map((c) => (
                                        <TableRow key={c.id}>
                                            <TableCell>
                                                <Link
                                                    href={route('app-instances.commands.show', [instance.id, c.id])}
                                                    className="font-medium hover:underline"
                                                >
                                                    {COMMAND_TYPE_LABELS[c.type] ?? c.type}
                                                </Link>
                                            </TableCell>
                                            <TableCell>
                                                <CommandStatusBadge status={c.status} />
                                            </TableCell>
                                            <TableCell className="text-sm">{issuerText(c) ?? '—'}</TableCell>
                                            <TableCell className="text-sm">{formatDateTime(c.started_at ?? c.issued_at)}</TableCell>
                                            <TableCell className="text-sm">{formatDuration(c.duration_seconds)}</TableCell>
                                            <TableCell className="text-sm">
                                                {c.type === 'deploy' && (c.pos_version_before || c.pos_version_after) ? (
                                                    <span dir="ltr" className="font-mono text-xs">
                                                        {c.pos_version_before ?? '—'} → {c.pos_version_after ?? '—'}
                                                    </span>
                                                ) : (
                                                    '—'
                                                )}
                                            </TableCell>
                                        </TableRow>
                                    ))}
                                </TableBody>
                            </Table>
                        )}
                    </CardContent>
                </Card>
            </div>
        </AppLayout>
    );
}

function Item({ label, value, ltr, danger }: { label: string; value: string | null | undefined; ltr?: boolean; danger?: boolean }) {
    return (
        <div className="px-5 py-3.5">
            <dt className="text-xs text-muted-foreground">{label}</dt>
            <dd className={cn('mt-1 font-medium', danger && 'text-bad', ltr && value && 'data text-start')}>{value || '—'}</dd>
        </div>
    );
}
