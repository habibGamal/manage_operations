import { Head, Link } from '@inertiajs/react';
import { useEcho } from '@laravel/echo-react';
import { useState } from 'react';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Badge } from '@/components/ui/badge';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu';
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Textarea } from '@/components/ui/textarea';
import { Switch } from '@/components/ui/switch';
import { Checkbox } from '@/components/ui/checkbox';
import { BackupIndicator } from '@/components/agent/backup-indicator';
import { AgentBadge } from '@/components/agent/status-badges';
import { useNow } from '@/hooks/use-now';
import { useFlashToasts } from '@/hooks/use-flash-toasts';
import type { AgentStatusPayload, AgentSummary, BackupStatusPayload, BackupSummary } from '@/types/agent';
import { AlertCircle, CheckCircle, Clock, MoreHorizontal, Play, Square, RefreshCw, Plus, Terminal } from 'lucide-react';
import { useForm, router } from '@inertiajs/react';
import { toast } from 'sonner';
import axios from 'axios';
import AppLayout from '@/layouts/app-layout';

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
    const now = useNow(15000, server_time);

    useFlashToasts();

    // Live agent presence for every shop (private channel `operations`).
    useEcho<AgentStatusPayload>('operations', '.AgentStatusUpdated', (payload) => {
        setAgentOverrides((prev) => ({ ...prev, [payload.instance_id]: payload.agent }));
    }, []);

    // Live backup light for every shop.
    useEcho<BackupStatusPayload>('operations', '.BackupStatusUpdated', (payload) => {
        setBackupOverrides((prev) => ({ ...prev, [payload.instance_id]: payload.backup }));
    }, []);

    const backupOf = (instance: AppInstance): BackupSummary => backupOverrides[instance.id] ?? instance.backup;

    const agentOf = (instance: AppInstance): AgentSummary | null => agentOverrides[instance.id] ?? instance.agent;

    const selectable = instances.filter((i) => agentOf(i));
    const allSelected = selectable.length > 0 && selectable.every((i) => selected.includes(i.id));

    const toggleOne = (id: number, checked: boolean) =>
        setSelected((prev) => (checked ? [...new Set([...prev, id])] : prev.filter((x) => x !== id)));

    const toggleAll = (checked: boolean) => setSelected(checked ? selectable.map((i) => i.id) : []);

    const deployViaAgent = (instance: AppInstance) => {
        router.post(route('app-instances.agent-commands.store', instance.id), { type: 'deploy' });
    };

    const deploySelected = () => {
        if (selected.length === 0) return;
        if (!confirm(`سيتم تحديث ${selected.length} من المتاجر. هل تريد المتابعة؟`)) return;

        router.post(route('agent-commands.bulk-deploy'), { ids: selected });
    };

    const { data, setData, post, put, delete: destroy, processing, errors, reset } = useForm({
        app_name: '',
        external_url: '',
        internal_url: '',
        management_secret_key: '',
        description: '',
        auto_deploy: false as boolean,
        is_active: true as boolean,
    });

    const { data: createData, setData: setCreateData, post: postCreate, processing: createProcessing, errors: createErrors, reset: resetCreate } = useForm({
        app_id: '',
        app_name: '',
        external_url: '',
        internal_url: '',
        management_secret_key: '',
        description: '',
        auto_deploy: false as boolean,
    });

    const { data: scriptData, setData: setScriptData, post: postScript, processing: scriptProcessing, errors: scriptErrors, reset: resetScript } = useForm({
        command: '',
        description: '',
    });

    const handleCreate = () => {
        postCreate(route('app-instances.store'), {
            onSuccess: () => {
                setShowCreateDialog(false);
                resetCreate();
                toast.success('تم إنشاء النسخة بنجاح');
            },
            onError: () => {
                toast.error('فشل في إنشاء النسخة');
            }
        });
    };

    const handleEdit = () => {
        if (!selectedInstance) return;

        put(route('app-instances.update', selectedInstance.id), {
            onSuccess: () => {
                setShowEditDialog(false);
                setSelectedInstance(null);
                reset();
                toast.success('تم تحديث النسخة بنجاح');
            },
            onError: () => {
                toast.error('فشل في تحديث النسخة');
            }
        });
    };

    const handleAction = async (instance: AppInstance, action: 'deploy' | 'stop' | 'start' | 'status') => {
        setIsLoading(prev => ({ ...prev, [instance.id]: true }));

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
                toast.error('حدث خطأ في العملية');
            }
        } finally {
            setIsLoading(prev => ({ ...prev, [instance.id]: false }));
        }
    };

    const handleCustomScript = () => {
        if (!selectedInstance) return;

        postScript(route('app-instances.custom-script', selectedInstance.id), {
            onSuccess: () => {
                setShowCustomScriptDialog(false);
                setSelectedInstance(null);
                resetScript();
                toast.success('تم تنفيذ الأمر بنجاح');
            },
            onError: () => {
                toast.error('فشل في تنفيذ الأمر');
            }
        });
    };

    const handleDelete = (instance: AppInstance) => {
        if (confirm('هل أنت متأكد من حذف هذه النسخة؟')) {
            destroy(route('app-instances.destroy', instance.id), {
                onSuccess: () => {
                    toast.success('تم حذف النسخة بنجاح');
                },
                onError: () => {
                    toast.error('فشل في حذف النسخة');
                }
            });
        }
    };

    const getStatusIcon = (status: string, isOnline: boolean) => {
        if (!isOnline) return <AlertCircle className="h-4 w-4 text-red-500" />;

        switch (status) {
            case 'running':
                return <CheckCircle className="h-4 w-4 text-green-500" />;
            case 'maintenance':
                return <Clock className="h-4 w-4 text-yellow-500" />;
            case 'stopped':
                return <Square className="h-4 w-4 text-red-500" />;
            case 'error':
                return <AlertCircle className="h-4 w-4 text-red-500" />;
            default:
                return <Clock className="h-4 w-4 text-gray-500" />;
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

    return (
            <AppLayout >
            <Head title="إدارة النسخ" />

            <div className="space-y-6">
                <div className="flex items-center justify-between">
                    <div>
                        <h1 className="text-3xl font-bold tracking-tight">إدارة النسخ</h1>
                        <p className="text-muted-foreground">
                            إدارة وتشغيل نسخ التطبيق المختلفة
                        </p>
                    </div>

                    <div className="flex items-center gap-2">
                    <Button variant="outline" onClick={deploySelected} disabled={selected.length === 0}>
                        <RefreshCw className="h-4 w-4 mr-2" />
                        تحديث المحدد{selected.length > 0 ? ` (${selected.length})` : ''}
                    </Button>
                    <Dialog open={showCreateDialog} onOpenChange={setShowCreateDialog}>
                        <DialogTrigger asChild>
                            <Button>
                                <Plus className="h-4 w-4 mr-2" />
                                إضافة نسخة جديدة
                            </Button>
                        </DialogTrigger>
                        <DialogContent className="max-w-md">
                            <DialogHeader>
                                <DialogTitle>إضافة نسخة جديدة</DialogTitle>
                                <DialogDescription>
                                    أضف نسخة جديدة من التطبيق للإدارة
                                </DialogDescription>
                            </DialogHeader>

                            <div className="space-y-4">
                                <div>
                                    <Label htmlFor="app_id">معرف النسخة</Label>
                                    <Input
                                        id="app_id"
                                        value={createData.app_id}
                                        onChange={(e) => setCreateData('app_id', e.target.value)}
                                        placeholder="larament_001"
                                    />
                                    {createErrors.app_id && <p className="text-sm text-red-500">{createErrors.app_id}</p>}
                                </div>

                                <div>
                                    <Label htmlFor="app_name">اسم النسخة</Label>
                                    <Input
                                        id="app_name"
                                        value={createData.app_name}
                                        onChange={(e) => setCreateData('app_name', e.target.value)}
                                        placeholder="المطعم الرئيسي"
                                    />
                                    {createErrors.app_name && <p className="text-sm text-red-500">{createErrors.app_name}</p>}
                                </div>

                                <div>
                                    <Label htmlFor="external_url">الرابط الخارجي</Label>
                                    <Input
                                        id="external_url"
                                        value={createData.external_url}
                                        onChange={(e) => setCreateData('external_url', e.target.value)}
                                        placeholder="http://localhost:8000"
                                    />
                                    {createErrors.external_url && <p className="text-sm text-red-500">{createErrors.external_url}</p>}
                                </div>

                                <div>
                                    <Label htmlFor="management_secret_key">مفتاح الإدارة</Label>
                                    <Input
                                        id="management_secret_key"
                                        type="password"
                                        value={createData.management_secret_key}
                                        onChange={(e) => setCreateData('management_secret_key', e.target.value)}
                                        placeholder="مفتاح الأمان"
                                    />
                                    {createErrors.management_secret_key && <p className="text-sm text-red-500">{createErrors.management_secret_key}</p>}
                                </div>

                                <div>
                                    <Label htmlFor="description">الوصف</Label>
                                    <Textarea
                                        id="description"
                                        value={createData.description}
                                        onChange={(e) => setCreateData('description', e.target.value)}
                                        placeholder="وصف النسخة..."
                                    />
                                </div>

                                <div className="flex items-center space-x-2">
                                    <Switch
                                        checked={createData.auto_deploy}
                                        onCheckedChange={(checked) => setCreateData('auto_deploy', checked)}
                                    />
                                    <Label>النشر التلقائي</Label>
                                </div>

                                <div className="flex justify-end space-x-2">
                                    <Button variant="outline" onClick={() => setShowCreateDialog(false)}>
                                        إلغاء
                                    </Button>
                                    <Button onClick={handleCreate} disabled={createProcessing}>
                                        إنشاء
                                    </Button>
                                </div>
                            </div>
                        </DialogContent>
                    </Dialog>
                    </div>
                </div>

                <Card>
                    <CardHeader>
                        <CardTitle>النسخ المسجلة</CardTitle>
                        <CardDescription>
                            قائمة بجميع نسخ التطبيق المسجلة وحالتها
                        </CardDescription>
                    </CardHeader>
                    <CardContent>
                        <Table>
                            <TableHeader>
                                <TableRow>
                                    <TableHead className="w-10">
                                        <Checkbox
                                            checked={allSelected}
                                            onCheckedChange={(checked) => toggleAll(checked === true)}
                                            disabled={selectable.length === 0}
                                            aria-label="تحديد الكل"
                                        />
                                    </TableHead>
                                    <TableHead>الوكيل</TableHead>
                                    <TableHead>الحالة</TableHead>
                                    <TableHead>النسخ الاحتياطي</TableHead>
                                    <TableHead>النسخة</TableHead>
                                    <TableHead>الرابط</TableHead>
                                    <TableHead>آخر اتصال</TableHead>
                                    <TableHead>آخر نشر</TableHead>
                                    <TableHead>الإعدادات</TableHead>
                                    <TableHead className="text-right">الإجراءات</TableHead>
                                </TableRow>
                            </TableHeader>
                            <TableBody>
                                {instances.map((instance) => (
                                    <TableRow key={instance.id}>
                                        <TableCell>
                                            <Checkbox
                                                checked={selected.includes(instance.id)}
                                                onCheckedChange={(checked) => toggleOne(instance.id, checked === true)}
                                                disabled={!agentOf(instance)}
                                                aria-label={`تحديد ${instance.app_name}`}
                                            />
                                        </TableCell>
                                        <TableCell>
                                            <AgentBadge agent={agentOf(instance)} />
                                        </TableCell>
                                        <TableCell>
                                            <div className="flex items-center space-x-2">
                                                {getStatusIcon(instance.status, instance.is_online)}
                                                <Badge variant={instance.status === 'running' ? 'default' : 'secondary'}>
                                                    {instance.status === 'running' ? 'يعمل' :
                                                     instance.status === 'maintenance' ? 'صيانة' :
                                                     instance.status === 'stopped' ? 'متوقف' : 'خطأ'}
                                                </Badge>
                                            </div>
                                        </TableCell>
                                        <TableCell>
                                            <Link href={route('app-instances.show', instance.id)} className="hover:underline">
                                                <BackupIndicator backup={backupOf(instance)} nowMs={now} />
                                            </Link>
                                        </TableCell>
                                        <TableCell>
                                            <div>
                                                <Link href={route('app-instances.show', instance.id)} className="font-medium hover:underline">
                                                    {instance.app_name}
                                                </Link>
                                                <div className="text-sm text-muted-foreground">{instance.app_id}</div>
                                            </div>
                                        </TableCell>
                                        <TableCell>
                                            <a
                                                href={instance.external_url}
                                                target="_blank"
                                                rel="noopener noreferrer"
                                                className="text-blue-600 hover:underline"
                                            >
                                                {instance.external_url}
                                            </a>
                                        </TableCell>
                                        <TableCell>
                                            <div className={`text-sm ${instance.is_online ? 'text-green-600' : 'text-red-600'}`}>
                                                {instance.last_ping_formatted}
                                            </div>
                                        </TableCell>
                                        <TableCell>
                                            <div className="text-sm text-muted-foreground">
                                                {instance.last_deploy_formatted}
                                            </div>
                                        </TableCell>
                                        <TableCell>
                                            <div className="flex space-x-2">
                                                {instance.auto_deploy && (
                                                    <Badge variant="outline">نشر تلقائي</Badge>
                                                )}
                                                {!instance.is_active && (
                                                    <Badge variant="destructive">غير نشط</Badge>
                                                )}
                                            </div>
                                        </TableCell>
                                        <TableCell className="text-right">
                                            <div className="flex items-center justify-end gap-2">
                                            {agentOf(instance) ? (
                                                <Button size="sm" onClick={() => deployViaAgent(instance)}>
                                                    <RefreshCw className="h-4 w-4 mr-2" />
                                                    تحديث
                                                </Button>
                                            ) : (
                                                <Button
                                                    size="sm"
                                                    variant="outline"
                                                    onClick={() => handleAction(instance, 'deploy')}
                                                    disabled={isLoading[instance.id]}
                                                >
                                                    <RefreshCw className="h-4 w-4 mr-2" />
                                                    تحديث (الطريقة القديمة)
                                                </Button>
                                            )}
                                            <DropdownMenu>
                                                <DropdownMenuTrigger asChild>
                                                    <Button variant="ghost" className="h-8 w-8 p-0">
                                                        <MoreHorizontal className="h-4 w-4" />
                                                    </Button>
                                                </DropdownMenuTrigger>
                                                <DropdownMenuContent align="end">
                                                    <DropdownMenuItem
                                                        onClick={() => handleAction(instance, 'status')}
                                                        disabled={isLoading[instance.id]}
                                                    >
                                                        <RefreshCw className="h-4 w-4 mr-2" />
                                                        تحديث الحالة
                                                    </DropdownMenuItem>
                                                    {instance.status === 'running' ? (
                                                        <DropdownMenuItem
                                                            onClick={() => handleAction(instance, 'stop')}
                                                            disabled={isLoading[instance.id]}
                                                        >
                                                            <Square className="h-4 w-4 mr-2" />
                                                            إيقاف
                                                        </DropdownMenuItem>
                                                    ) : (
                                                        <DropdownMenuItem
                                                            onClick={() => handleAction(instance, 'start')}
                                                            disabled={isLoading[instance.id]}
                                                        >
                                                            <Play className="h-4 w-4 mr-2" />
                                                            تشغيل
                                                        </DropdownMenuItem>
                                                    )}
                                                    <DropdownMenuItem onClick={() => openCustomScriptDialog(instance)}>
                                                        <Terminal className="h-4 w-4 mr-2" />
                                                        تنفيذ أمر
                                                    </DropdownMenuItem>
                                                    <DropdownMenuItem onClick={() => openEditDialog(instance)}>
                                                        تعديل
                                                    </DropdownMenuItem>
                                                    <DropdownMenuItem
                                                        onClick={() => handleDelete(instance)}
                                                        className="text-red-600"
                                                    >
                                                        حذف
                                                    </DropdownMenuItem>
                                                </DropdownMenuContent>
                                            </DropdownMenu>
                                            </div>
                                        </TableCell>
                                    </TableRow>
                                ))}
                            </TableBody>
                        </Table>
                    </CardContent>
                </Card>
            </div>

            {/* Edit Dialog */}
            <Dialog open={showEditDialog} onOpenChange={setShowEditDialog}>
                <DialogContent className="max-w-md">
                    <DialogHeader>
                        <DialogTitle>تعديل النسخة</DialogTitle>
                        <DialogDescription>
                            تعديل معلومات النسخة
                        </DialogDescription>
                    </DialogHeader>

                    <div className="space-y-4">
                        <div>
                            <Label htmlFor="edit_app_name">اسم النسخة</Label>
                            <Input
                                id="edit_app_name"
                                value={data.app_name}
                                onChange={(e) => setData('app_name', e.target.value)}
                            />
                        </div>

                        <div>
                            <Label htmlFor="edit_description">الوصف</Label>
                            <Textarea
                                id="edit_description"
                                value={data.description}
                                onChange={(e) => setData('description', e.target.value)}
                            />
                        </div>

                        <div className="flex items-center space-x-2">
                            <Switch
                                checked={data.auto_deploy}
                                onCheckedChange={(checked) => setData('auto_deploy', checked)}
                            />
                            <Label>النشر التلقائي</Label>
                        </div>

                        <div className="flex items-center space-x-2">
                            <Switch
                                checked={data.is_active}
                                onCheckedChange={(checked) => setData('is_active', checked)}
                            />
                            <Label>نشط</Label>
                        </div>

                        <div className="flex justify-end space-x-2">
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
                        <DialogTitle>تنفيذ أمر مخصص</DialogTitle>
                        <DialogDescription>
                            تنفيذ أمر artisan على النسخة المحددة
                        </DialogDescription>
                    </DialogHeader>

                    <div className="space-y-4">
                        <div>
                            <Label htmlFor="command">الأمر</Label>
                            <Input
                                id="command"
                                value={scriptData.command}
                                onChange={(e) => setScriptData('command', e.target.value)}
                                placeholder="php artisan cache:clear"
                            />
                            {scriptErrors.command && <p className="text-sm text-red-500">{scriptErrors.command}</p>}
                        </div>

                        <div>
                            <Label htmlFor="script_description">الوصف</Label>
                            <Input
                                id="script_description"
                                value={scriptData.description}
                                onChange={(e) => setScriptData('description', e.target.value)}
                                placeholder="وصف العملية..."
                            />
                        </div>

                        <div className="flex justify-end space-x-2">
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
