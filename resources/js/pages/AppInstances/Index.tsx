import { BackupIndicator } from '@/components/agent/backup-indicator';
import { AgentBadge } from '@/components/agent/status-badges';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog';
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Switch } from '@/components/ui/switch';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Textarea } from '@/components/ui/textarea';
import { useNow } from '@/hooks/use-now';
import AppLayout from '@/layouts/app-layout';
import { formatAgo } from '@/lib/backup';
import { shopHealth, TONE_BG, TONE_TEXT, type Tone } from '@/lib/fleet';
import { cn } from '@/lib/utils';
import type { AgentStatusPayload, AgentSummary, BackupStatusPayload, BackupSummary } from '@/types/agent';
import { Head, Link, router, useForm } from '@inertiajs/react';
import { useEcho } from '@laravel/echo-react';
import axios from 'axios';
import { Activity, MoreHorizontal, Pencil, Play, Plus, RefreshCw, Search, Square, Terminal, Trash2 } from 'lucide-react';
import type { ReactNode } from 'react';
import { useEffect, useState } from 'react';
import { toast } from 'sonner';

interface AppInstance {
    id: number;
    app_id: string;
    app_name: string;
    external_url: string;
    status: 'running' | 'maintenance' | 'stopped' | 'error';
    status_color: string;
    is_online: boolean;
    last_ping_formatted: string;
    last_deploy_formatted: string;
    last_ping_at: string | null;
    last_deploy_at: string | null;
    is_active: boolean;
    auto_deploy: boolean;
    description?: string;
    server_info?: Record<string, unknown>;
    agent: AgentSummary | null;
    backup: BackupSummary;
}

interface IndexProps {
    instances: AppInstance[];
    server_time: string;
}

export default function Index({ instances, server_time }: IndexProps) {
    const [selectedInstance, setSelectedInstance] = useState<AppInstance | null>(null);
    const [showCreateDialog, setShowCreateDialog] = useState(false);
    const [showEditDialog, setShowEditDialog] = useState(false);
    const [showCustomScriptDialog, setShowCustomScriptDialog] = useState(false);
    const [isLoading, setIsLoading] = useState<{ [key: number]: boolean }>({});
    const [selected, setSelected] = useState<number[]>([]);
    const [agentOverrides, setAgentOverrides] = useState<Record<number, AgentSummary>>({});
    const [backupOverrides, setBackupOverrides] = useState<Record<number, BackupSummary>>({});
    const [pings, setPings] = useState<Record<number, PingState>>({});
    const [checking, setChecking] = useState(false);
    const [filter, setFilter] = useState<'all' | 'attention'>('all');
    const [query, setQuery] = useState('');
    const now = useNow(15000, server_time);

    // Live agent presence for every shop (private channel `operations`).
    useEcho<AgentStatusPayload>(
        'operations',
        '.AgentStatusUpdated',
        (payload) => {
            setAgentOverrides((prev) => ({ ...prev, [payload.instance_id]: payload.agent }));
        },
        [],
    );

    // Live backup light for every shop.
    useEcho<BackupStatusPayload>(
        'operations',
        '.BackupStatusUpdated',
        (payload) => {
            setBackupOverrides((prev) => ({ ...prev, [payload.instance_id]: payload.backup }));
        },
        [],
    );

    // Ask every shop for its status every 5 seconds while this page is visible.
    // The next check starts only after the previous one answered, so slow shops never pile up requests.
    useEffect(() => {
        let stopped = false;
        let timer: ReturnType<typeof setTimeout> | undefined;

        const schedule = () => {
            if (!stopped) timer = setTimeout(check, CHECK_EVERY_MS);
        };

        const check = async () => {
            if (stopped) return;
            if (document.visibilityState !== 'visible') return schedule();

            setChecking(true);
            try {
                const { data } = await axios.post<{ instances: (PingState & { id: number })[] }>(route('app-instances.check-all'));
                setPings(Object.fromEntries(data.instances.map(({ id, ...ping }) => [id, ping])));
            } catch {
                // a failed round is simply retried on the next tick
            } finally {
                setChecking(false);
                schedule();
            }
        };

        const onVisible = () => {
            if (document.visibilityState === 'visible') {
                clearTimeout(timer);
                check();
            }
        };

        check();
        document.addEventListener('visibilitychange', onVisible);

        return () => {
            stopped = true;
            clearTimeout(timer);
            document.removeEventListener('visibilitychange', onVisible);
        };
    }, []);

    const pingOf = (instance: AppInstance): PingState => pings[instance.id] ?? instance;

    const backupOf = (instance: AppInstance): BackupSummary => backupOverrides[instance.id] ?? instance.backup;

    const agentOf = (instance: AppInstance): AgentSummary | null => agentOverrides[instance.id] ?? instance.agent;

    const selectable = instances.filter((i) => agentOf(i));
    const allSelected = selectable.length > 0 && selectable.every((i) => selected.includes(i.id));

    const toggleOne = (id: number, checked: boolean) => setSelected((prev) => (checked ? [...new Set([...prev, id])] : prev.filter((x) => x !== id)));

    const toggleAll = (checked: boolean) => setSelected(checked ? selectable.map((i) => i.id) : []);

    const deployViaAgent = (instance: AppInstance) => {
        router.post(route('app-instances.agent-commands.store', instance.id), { type: 'deploy' });
    };

    const deploySelected = () => {
        if (selected.length === 0) return;
        if (!confirm(`سيتم تحديث ${selected.length} من المتاجر. هل تريد المتابعة؟`)) return;

        router.post(route('agent-commands.bulk-deploy'), { ids: selected });
    };

    const {
        data,
        setData,
        put,
        delete: destroy,
        processing,
        reset,
    } = useForm({
        app_name: '',
        external_url: '',
        internal_url: '',
        management_secret_key: '',
        description: '',
        auto_deploy: false as boolean,
        is_active: true as boolean,
    });

    const {
        data: createData,
        setData: setCreateData,
        post: postCreate,
        processing: createProcessing,
        errors: createErrors,
        reset: resetCreate,
    } = useForm({
        app_id: '',
        app_name: '',
        external_url: '',
        internal_url: '',
        management_secret_key: '',
        description: '',
        auto_deploy: false as boolean,
    });

    const {
        data: scriptData,
        setData: setScriptData,
        post: postScript,
        processing: scriptProcessing,
        errors: scriptErrors,
        reset: resetScript,
    } = useForm({
        command: '',
        description: '',
    });

    const handleCreate = () => {
        postCreate(route('app-instances.store'), {
            onSuccess: () => {
                setShowCreateDialog(false);
                resetCreate();
                toast.success('تمت إضافة المتجر');
            },
            onError: () => {
                toast.error('تعذّرت إضافة المتجر، راجع الحقول المظللة.');
            },
        });
    };

    const handleEdit = () => {
        if (!selectedInstance) return;

        put(route('app-instances.update', selectedInstance.id), {
            onSuccess: () => {
                setShowEditDialog(false);
                setSelectedInstance(null);
                reset();
                toast.success('تم حفظ بيانات المتجر');
            },
            onError: () => {
                toast.error('تعذّر حفظ بيانات المتجر.');
            },
        });
    };

    const handleAction = async (instance: AppInstance, action: 'deploy' | 'stop' | 'start' | 'status') => {
        setIsLoading((prev) => ({ ...prev, [instance.id]: true }));

        try {
            const url = route(`app-instances.${action}`, instance.id);

            const response = await axios({
                method: action === 'status' ? 'GET' : 'POST',
                url,
            });

            const result = response.data;

            if (result.success) {
                toast.success(result.message);
                router.reload({ only: ['instances'] });
            } else {
                toast.error(result.message);
            }
        } catch (error: unknown) {
            if (axios.isAxiosError(error) && error.response?.data?.message) {
                toast.error(error.response.data.message);
            } else {
                toast.error('تعذّر الاتصال بالمتجر.');
            }
        } finally {
            setIsLoading((prev) => ({ ...prev, [instance.id]: false }));
        }
    };

    const handleCustomScript = () => {
        if (!selectedInstance) return;

        postScript(route('app-instances.custom-script', selectedInstance.id), {
            onSuccess: () => {
                setShowCustomScriptDialog(false);
                setSelectedInstance(null);
                resetScript();
                toast.success('أُرسل الأمر إلى المتجر');
            },
            onError: () => {
                toast.error('تعذّر إرسال الأمر.');
            },
        });
    };

    const handleDelete = (instance: AppInstance) => {
        if (confirm(`سيُحذف المتجر «${instance.app_name}» من هذه اللوحة. هل تريد المتابعة؟`)) {
            destroy(route('app-instances.destroy', instance.id), {
                onSuccess: () => {
                    toast.success('تم حذف المتجر');
                },
                onError: () => {
                    toast.error('تعذّر حذف المتجر.');
                },
            });
        }
    };

    const openEditDialog = (instance: AppInstance) => {
        setSelectedInstance(instance);
        setData({
            app_name: instance.app_name,
            external_url: instance.external_url,
            internal_url: '',
            management_secret_key: '',
            description: instance.description || '',
            auto_deploy: instance.auto_deploy,
            is_active: instance.is_active,
        });
        setShowEditDialog(true);
    };

    const openCustomScriptDialog = (instance: AppInstance) => {
        setSelectedInstance(instance);
        setScriptData({
            command: 'php artisan ',
            description: '',
        });
        setShowCustomScriptDialog(true);
    };

    const rows = instances.map((instance) => {
        const agent = agentOf(instance);
        const backup = backupOf(instance);
        const ping = pingOf(instance);

        return {
            instance: { ...instance, ...ping },
            agent,
            backup,
            health: shopHealth({
                is_active: instance.is_active,
                agent,
                backup,
                legacy_online: ping.is_online,
                legacy_pinged: ping.last_ping_at !== null,
            }),
        };
    });

    const counts = {
        // A shop counts as connected when its agent is online, or (no agent) when it answered the status check.
        online: rows.filter((r) => (r.agent ? r.agent.online : r.instance.is_online)).length,
        offline: rows.filter((r) => r.instance.is_active && (r.agent ? !r.agent.online : !r.instance.is_online && r.instance.last_ping_at !== null))
            .length,
        attention: rows.filter((r) => r.health.tone === 'bad' || r.health.tone === 'warn').length,
        noAgent: rows.filter((r) => !r.agent).length,
    };

    const needle = query.trim().toLowerCase();
    const visible = rows.filter(
        (r) =>
            (filter === 'all' || r.health.tone === 'bad' || r.health.tone === 'warn') &&
            (needle === '' || r.instance.app_name.toLowerCase().includes(needle) || r.instance.app_id.toLowerCase().includes(needle)),
    );

    return (
        <AppLayout>
            <Head title="المتاجر" />

            <div className="flex flex-wrap items-end justify-between gap-4">
                <div>
                    <h1 className="text-2xl font-semibold">المتاجر</h1>
                    <dl className="mt-2 flex flex-wrap gap-x-5 gap-y-1 text-sm text-muted-foreground">
                        <Stat label="متجرًا مسجّلًا" value={instances.length} />
                        <Stat label="متصل" value={counts.online} tone="ok" />
                        {counts.offline > 0 && <Stat label="غير متصل" value={counts.offline} tone="bad" />}
                        {counts.attention > 0 && <Stat label="يحتاج انتباهًا" value={counts.attention} tone="warn" />}
                        {counts.noAgent > 0 && <Stat label="بلا وكيل" value={counts.noAgent} tone="off" />}
                    </dl>
                </div>

                <div className="flex items-center gap-2">
                    <Button variant="outline" onClick={deploySelected} disabled={selected.length === 0}>
                        <RefreshCw />
                        تحديث المحدد{selected.length > 0 ? ` (${selected.length})` : ''}
                    </Button>
                    <Dialog open={showCreateDialog} onOpenChange={setShowCreateDialog}>
                        <DialogTrigger asChild>
                            <Button>
                                <Plus />
                                إضافة متجر
                            </Button>
                        </DialogTrigger>
                        <DialogContent className="max-w-md">
                            <DialogHeader>
                                <DialogTitle>إضافة متجر</DialogTitle>
                                <DialogDescription>سجّل متجرًا جديدًا لمتابعته وتحديثه من هنا.</DialogDescription>
                            </DialogHeader>

                            <div className="grid gap-4">
                                <Field id="app_id" label="معرّف المتجر" error={createErrors.app_id}>
                                    <Input
                                        id="app_id"
                                        dir="ltr"
                                        value={createData.app_id}
                                        onChange={(e) => setCreateData('app_id', e.target.value)}
                                        placeholder="larament_001"
                                    />
                                </Field>
                                <Field id="app_name" label="اسم المتجر" error={createErrors.app_name}>
                                    <Input
                                        id="app_name"
                                        value={createData.app_name}
                                        onChange={(e) => setCreateData('app_name', e.target.value)}
                                        placeholder="المطعم الرئيسي"
                                    />
                                </Field>
                                <Field id="external_url" label="رابط المتجر" error={createErrors.external_url}>
                                    <Input
                                        id="external_url"
                                        dir="ltr"
                                        value={createData.external_url}
                                        onChange={(e) => setCreateData('external_url', e.target.value)}
                                        placeholder="https://shop.example.com"
                                    />
                                </Field>
                                <Field id="management_secret_key" label="مفتاح الإدارة" error={createErrors.management_secret_key}>
                                    <Input
                                        id="management_secret_key"
                                        type="password"
                                        dir="ltr"
                                        value={createData.management_secret_key}
                                        onChange={(e) => setCreateData('management_secret_key', e.target.value)}
                                    />
                                </Field>
                                <Field id="description" label="ملاحظات">
                                    <Textarea
                                        id="description"
                                        value={createData.description}
                                        onChange={(e) => setCreateData('description', e.target.value)}
                                    />
                                </Field>
                                <label className="flex items-center gap-2.5 text-sm">
                                    <Switch checked={createData.auto_deploy} onCheckedChange={(checked) => setCreateData('auto_deploy', checked)} />
                                    التحديث التلقائي
                                </label>
                                <div className="flex justify-end gap-2">
                                    <Button variant="outline" onClick={() => setShowCreateDialog(false)}>
                                        إلغاء
                                    </Button>
                                    <Button onClick={handleCreate} disabled={createProcessing}>
                                        إضافة المتجر
                                    </Button>
                                </div>
                            </div>
                        </DialogContent>
                    </Dialog>
                </div>
            </div>

            {rows.length > 0 && (
                <section aria-label="لوحة المتاجر" className="mt-6">
                    <ul className="flex flex-wrap gap-1.5">
                        {rows.map(({ instance, health }) => (
                            <li key={instance.id}>
                                <Link
                                    href={route('app-instances.show', instance.id)}
                                    title={`${instance.app_name}: ${health.label}`}
                                    aria-label={`${instance.app_name}: ${health.label}`}
                                    className={cn('block size-5 rounded-[3px] transition-transform hover:scale-125', TONE_BG[health.tone])}
                                />
                            </li>
                        ))}
                    </ul>
                </section>
            )}

            <section className="mt-6 overflow-hidden rounded-lg border bg-card">
                <div className="flex flex-wrap items-center justify-between gap-3 border-b px-4 py-3">
                    <div role="tablist" aria-label="تصفية المتاجر" className="flex gap-1 rounded-md bg-muted p-0.5 text-sm">
                        {(
                            [
                                ['all', `الكل (${rows.length})`],
                                ['attention', `يحتاج انتباهًا (${counts.attention})`],
                            ] as const
                        ).map(([key, label]) => (
                            <button
                                key={key}
                                role="tab"
                                aria-selected={filter === key}
                                onClick={() => setFilter(key)}
                                className={cn(
                                    'rounded px-3 py-1',
                                    filter === key ? 'bg-card font-medium shadow-xs' : 'text-muted-foreground hover:text-foreground',
                                )}
                            >
                                {label}
                            </button>
                        ))}
                    </div>
                    <div className="flex w-full flex-wrap items-center gap-3 sm:w-auto">
                        <span
                            className="flex items-center gap-2 text-xs text-muted-foreground"
                            title="تُفحص حالة كل المتاجر كل 5 ثوانٍ ما دامت الصفحة مفتوحة"
                        >
                            <span
                                aria-hidden
                                className={cn(
                                    'size-1.5 rounded-full bg-signal transition-opacity',
                                    checking ? 'animate-pulse opacity-100' : 'opacity-40',
                                )}
                            />
                            فحص تلقائي كل 5 ثوانٍ
                        </span>
                        <div className="relative w-full sm:w-64">
                            <Search className="pointer-events-none absolute start-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
                            <Input
                                value={query}
                                onChange={(e) => setQuery(e.target.value)}
                                placeholder="ابحث باسم المتجر أو معرّفه"
                                aria-label="بحث"
                                className="ps-8"
                            />
                        </div>
                    </div>
                </div>

                {rows.length === 0 ? (
                    <div className="px-6 py-16 text-center">
                        <p className="font-medium">لا توجد متاجر بعد</p>
                        <p className="mt-1 text-sm text-muted-foreground">أضف أول متجر، أو ثبّت الوكيل على جهاز المتجر ليظهر هنا تلقائيًا.</p>
                    </div>
                ) : visible.length === 0 ? (
                    <p className="px-6 py-12 text-center text-sm text-muted-foreground">
                        {filter === 'attention' && needle === '' ? 'كل المتاجر تعمل كما يجب.' : 'لا توجد متاجر مطابقة للبحث.'}
                    </p>
                ) : (
                    <Table>
                        <TableHeader>
                            <TableRow className="hover:bg-transparent">
                                <TableHead className="w-10 ps-4">
                                    <Checkbox
                                        checked={allSelected}
                                        onCheckedChange={(checked) => toggleAll(checked === true)}
                                        disabled={selectable.length === 0}
                                        aria-label="تحديد كل المتاجر التي لها وكيل"
                                    />
                                </TableHead>
                                <TableHead>المتجر</TableHead>
                                <TableHead>الوكيل</TableHead>
                                <TableHead>النسخ الاحتياطي</TableHead>
                                <TableHead>آخر اتصال</TableHead>
                                <TableHead>آخر تحديث</TableHead>
                                <TableHead className="w-0 pe-4">
                                    <span className="sr-only">الإجراءات</span>
                                </TableHead>
                            </TableRow>
                        </TableHeader>
                        <TableBody>
                            {visible.map(({ instance, agent, backup, health }) => (
                                <TableRow key={instance.id} className="group">
                                    <TableCell className="relative ps-4">
                                        <span aria-hidden className={cn('absolute inset-y-0 start-0 w-[3px]', TONE_BG[health.tone])} />
                                        <Checkbox
                                            checked={selected.includes(instance.id)}
                                            onCheckedChange={(checked) => toggleOne(instance.id, checked === true)}
                                            disabled={!agent}
                                            aria-label={`تحديد ${instance.app_name}`}
                                        />
                                    </TableCell>
                                    <TableCell className="min-w-56">
                                        <div className="flex flex-wrap items-center gap-2">
                                            <Link href={route('app-instances.show', instance.id)} className="font-medium hover:underline">
                                                {instance.app_name}
                                            </Link>
                                            {!instance.is_active && <Tag tone="bad">غير نشط</Tag>}
                                            {instance.auto_deploy && <Tag>تحديث تلقائي</Tag>}
                                            {instance.status !== 'running' && (
                                                <Tag tone="warn">{LEGACY_STATUS[instance.status] ?? instance.status}</Tag>
                                            )}
                                        </div>
                                        <div className="mt-0.5 flex flex-wrap items-center gap-x-3 text-muted-foreground">
                                            <span className="data">{instance.app_id}</span>
                                            <a
                                                href={instance.external_url}
                                                target="_blank"
                                                rel="noopener noreferrer"
                                                className="data hover:text-signal hover:underline"
                                            >
                                                {instance.external_url.replace(/^https?:\/\//, '')}
                                            </a>
                                        </div>
                                    </TableCell>
                                    <TableCell>
                                        <AgentBadge agent={agent} />
                                    </TableCell>
                                    <TableCell>
                                        <Link href={route('app-instances.show', instance.id)} className="hover:underline">
                                            <BackupIndicator backup={backup} nowMs={now} />
                                        </Link>
                                    </TableCell>
                                    <TableCell
                                        className={cn('text-sm', (agent ? agent.online : instance.is_online) ? 'text-foreground' : 'text-bad')}
                                    >
                                        {formatAgo(agent?.last_heartbeat_at ?? instance.last_ping_at, now)}
                                    </TableCell>
                                    <TableCell className="text-sm text-muted-foreground">
                                        {instance.last_deploy_at ? formatAgo(instance.last_deploy_at, now) : 'لم يُحدَّث بعد'}
                                    </TableCell>
                                    <TableCell className="pe-4">
                                        <div className="flex items-center justify-end gap-1">
                                            {agent ? (
                                                <Button size="sm" variant="outline" onClick={() => deployViaAgent(instance)}>
                                                    <RefreshCw />
                                                    تحديث
                                                </Button>
                                            ) : (
                                                <Button
                                                    size="sm"
                                                    variant="outline"
                                                    onClick={() => handleAction(instance, 'deploy')}
                                                    disabled={isLoading[instance.id]}
                                                >
                                                    <RefreshCw />
                                                    تحديث بالطريقة القديمة
                                                </Button>
                                            )}
                                            <DropdownMenu>
                                                <DropdownMenuTrigger asChild>
                                                    <Button
                                                        variant="ghost"
                                                        size="icon"
                                                        className="size-8"
                                                        aria-label={`إجراءات ${instance.app_name}`}
                                                    >
                                                        <MoreHorizontal />
                                                    </Button>
                                                </DropdownMenuTrigger>
                                                <DropdownMenuContent align="end">
                                                    <DropdownMenuItem
                                                        onClick={() => handleAction(instance, 'status')}
                                                        disabled={isLoading[instance.id]}
                                                    >
                                                        <Activity />
                                                        فحص الحالة
                                                    </DropdownMenuItem>
                                                    {instance.status === 'running' ? (
                                                        <DropdownMenuItem
                                                            onClick={() => handleAction(instance, 'stop')}
                                                            disabled={isLoading[instance.id]}
                                                        >
                                                            <Square />
                                                            إيقاف
                                                        </DropdownMenuItem>
                                                    ) : (
                                                        <DropdownMenuItem
                                                            onClick={() => handleAction(instance, 'start')}
                                                            disabled={isLoading[instance.id]}
                                                        >
                                                            <Play />
                                                            تشغيل
                                                        </DropdownMenuItem>
                                                    )}
                                                    <DropdownMenuItem onClick={() => openCustomScriptDialog(instance)}>
                                                        <Terminal />
                                                        تنفيذ أمر
                                                    </DropdownMenuItem>
                                                    <DropdownMenuItem onClick={() => openEditDialog(instance)}>
                                                        <Pencil />
                                                        تعديل
                                                    </DropdownMenuItem>
                                                    <DropdownMenuSeparator />
                                                    <DropdownMenuItem onClick={() => handleDelete(instance)} variant="destructive">
                                                        <Trash2 />
                                                        حذف المتجر
                                                    </DropdownMenuItem>
                                                </DropdownMenuContent>
                                            </DropdownMenu>
                                        </div>
                                    </TableCell>
                                </TableRow>
                            ))}
                        </TableBody>
                    </Table>
                )}
            </section>

            {/* Edit Dialog */}
            <Dialog open={showEditDialog} onOpenChange={setShowEditDialog}>
                <DialogContent className="max-w-md">
                    <DialogHeader>
                        <DialogTitle>تعديل المتجر</DialogTitle>
                        <DialogDescription>غيّر اسم المتجر وإعداداته.</DialogDescription>
                    </DialogHeader>

                    <div className="grid gap-4">
                        <div>
                            <Label htmlFor="edit_app_name">اسم المتجر</Label>
                            <Input id="edit_app_name" value={data.app_name} onChange={(e) => setData('app_name', e.target.value)} />
                        </div>

                        <div>
                            <Label htmlFor="edit_description">ملاحظات</Label>
                            <Textarea id="edit_description" value={data.description} onChange={(e) => setData('description', e.target.value)} />
                        </div>

                        <div className="flex items-center gap-2.5">
                            <Switch id="edit_auto_deploy" checked={data.auto_deploy} onCheckedChange={(checked) => setData('auto_deploy', checked)} />
                            <Label htmlFor="edit_auto_deploy">التحديث التلقائي</Label>
                        </div>

                        <div className="flex items-center gap-2.5">
                            <Switch id="edit_is_active" checked={data.is_active} onCheckedChange={(checked) => setData('is_active', checked)} />
                            <Label htmlFor="edit_is_active">نشط</Label>
                        </div>

                        <div className="flex justify-end gap-2">
                            <Button variant="outline" onClick={() => setShowEditDialog(false)}>
                                إلغاء
                            </Button>
                            <Button onClick={handleEdit} disabled={processing}>
                                حفظ
                            </Button>
                        </div>
                    </div>
                </DialogContent>
            </Dialog>

            {/* Custom Script Dialog */}
            <Dialog open={showCustomScriptDialog} onOpenChange={setShowCustomScriptDialog}>
                <DialogContent className="max-w-md">
                    <DialogHeader>
                        <DialogTitle>تنفيذ أمر</DialogTitle>
                        <DialogDescription>يُنفَّذ أمر artisan على جهاز المتجر.</DialogDescription>
                    </DialogHeader>

                    <div className="grid gap-4">
                        <div>
                            <Label htmlFor="command">الأمر</Label>
                            <Input
                                id="command"
                                dir="ltr"
                                className="font-mono"
                                value={scriptData.command}
                                onChange={(e) => setScriptData('command', e.target.value)}
                                placeholder="php artisan cache:clear"
                            />
                            {scriptErrors.command && <p className="text-sm text-bad">{scriptErrors.command}</p>}
                        </div>

                        <div>
                            <Label htmlFor="script_description">سبب التنفيذ</Label>
                            <Input
                                id="script_description"
                                value={scriptData.description}
                                onChange={(e) => setScriptData('description', e.target.value)}
                            />
                        </div>

                        <div className="flex justify-end gap-2">
                            <Button variant="outline" onClick={() => setShowCustomScriptDialog(false)}>
                                إلغاء
                            </Button>
                            <Button onClick={handleCustomScript} disabled={scriptProcessing}>
                                تنفيذ
                            </Button>
                        </div>
                    </div>
                </DialogContent>
            </Dialog>
        </AppLayout>
    );
}

const CHECK_EVERY_MS = 5000;

type PingState = Pick<AppInstance, 'status' | 'is_online' | 'last_ping_at'>;

const LEGACY_STATUS: Record<string, string> = { maintenance: 'صيانة', stopped: 'متوقف', error: 'خطأ' };

function Stat({ label, value, tone }: { label: string; value: number; tone?: Tone }) {
    return (
        <div className="flex items-baseline gap-1.5">
            {tone && <span aria-hidden className={cn('size-2 translate-y-[-1px] self-center rounded-full', TONE_BG[tone])} />}
            <dt className="order-last">{label}</dt>
            <dd className={cn('font-semibold tabular-nums', tone ? TONE_TEXT[tone] : 'text-foreground')}>{value}</dd>
        </div>
    );
}

function Tag({ children, tone }: { children: ReactNode; tone?: 'warn' | 'bad' }) {
    return (
        <span
            className={cn(
                'rounded-sm border px-1.5 text-xs leading-5',
                tone === 'bad' ? 'border-bad/30 text-bad' : tone === 'warn' ? 'border-warn/40 text-warn' : 'border-border text-muted-foreground',
            )}
        >
            {children}
        </span>
    );
}

function Field({ id, label, error, children }: { id: string; label: string; error?: string; children: ReactNode }) {
    return (
        <div className="grid gap-1.5">
            <Label htmlFor={id}>{label}</Label>
            {children}
            {error && <p className="text-sm text-bad">{error}</p>}
        </div>
    );
}
