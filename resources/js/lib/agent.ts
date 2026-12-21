import type { AgentSummary, CommandEvent, CommandStatus, CommandSummary } from '@/types/agent';

export const STALE_HEARTBEAT_SECONDS = 90;

export const COMMAND_STATUS_LABELS: Record<CommandStatus, string> = {
    queued: 'بانتظار اتصال المتجر',
    delivered: 'تم الاستلام',
    running: 'قيد التنفيذ',
    succeeded: 'تم بنجاح',
    failed: 'فشل',
    rejected: 'تم رفض الأمر',
    expired: 'انتهت مهلة الأمر',
};

export const COMMAND_TYPE_LABELS: Record<string, string> = {
    deploy: 'تحديث النظام',
    ping: 'اختبار الاتصال',
    'backup.enable': 'تفعيل النسخ الاحتياطي',
    'backup.disable': 'إيقاف النسخ الاحتياطي',
    'backup.now': 'نسخ احتياطي فوري',
    'backup.apply_config': 'إعادة تشغيل قاعدة البيانات لتفعيل النسخ',
    'backup.full_now': 'نسخة كاملة فورية',
    'backup.restore': 'استعادة قاعدة البيانات',
    'backup.verify': 'فحص مطابقة قاعدة البيانات',
};

export const MAIN_DEPLOY_STEPS = ['backup', 'maintenance_on', 'pull', 'deploy_sh', 'db_config', 'maintenance_off', 'health'];

const STEP_LABELS: Record<string, string> = {
    backup: 'نسخ احتياطي',
    db_config: 'ضبط إعدادات قاعدة البيانات',
    db_restart: 'إعادة تشغيل قاعدة البيانات',
    db_verify: 'التحقق من إعدادات قاعدة البيانات',
    maintenance_on: 'تفعيل وضع الصيانة',
    pull: 'سحب التحديثات',
    deploy_sh: 'تنفيذ سكربت التحديث',
    maintenance_off: 'إيقاف وضع الصيانة',
    health: 'فحص سلامة النظام',
};

export function stepLabel(key: string, fallback: string): string {
    return STEP_LABELS[key] ?? fallback ?? key;
}

export function isFinalStatus(status: CommandStatus): boolean {
    return !['queued', 'delivered', 'running'].includes(status);
}

export type StepStatus = 'started' | 'done' | 'failed' | 'skipped';

export interface LogLine {
    seq: number;
    stream: string;
    line: string;
}

export interface Step {
    key: string;
    label: string;
    status: StepStatus;
    startedAt: string | null;
    endedAt: string | null;
    /** last lines logged while this step was active */
    lines: LogLine[];
}

const STEP_TAIL = 30;

/** Fold the ordered event list into steps (each with its last log lines). */
export function reduceSteps(events: CommandEvent[]): Step[] {
    const steps: Step[] = [];
    let active: Step | null = null;

    for (const event of events) {
        if (event.type === 'step') {
            const key = String(event.data.key ?? '');
            const status = String(event.data.status ?? 'started') as StepStatus;
            const label = String(event.data.label ?? key);

            let step = steps.find((s) => s.key === key);

            if (!step) {
                step = { key, label, status, startedAt: null, endedAt: null, lines: [] };
                steps.push(step);
            }

            step.label = label;
            step.status = status;

            if (status === 'started') {
                step.startedAt = event.at;
                step.endedAt = null;
                active = step;
            } else {
                step.startedAt ??= event.at;
                step.endedAt = event.at;
                if (active === step) active = null;
            }
        } else if (event.type === 'log' && active) {
            active.lines.push({
                seq: event.seq,
                stream: String(event.data.stream ?? 'stdout'),
                line: String(event.data.line ?? ''),
            });
            if (active.lines.length > STEP_TAIL) active.lines.shift();
        }
    }

    return steps;
}

/** Share of the main deploy steps that are finished, 0-100. */
export function deployProgress(steps: Step[], status: CommandStatus): number {
    if (status === 'succeeded') return 100;

    const finished = MAIN_DEPLOY_STEPS.filter((key) => {
        const step = steps.find((s) => s.key === key);
        return step && (step.status === 'done' || step.status === 'skipped');
    }).length;

    return Math.round((finished / MAIN_DEPLOY_STEPS.length) * 100);
}

export function currentStep(steps: Step[]): Step | null {
    for (let i = steps.length - 1; i >= 0; i--) {
        if (steps[i].status === 'started') return steps[i];
    }

    return steps.length > 0 ? steps[steps.length - 1] : null;
}

/** Merge events by seq, keeping order and dropping duplicates. */
export function mergeEvents(current: CommandEvent[], incoming: CommandEvent[]): CommandEvent[] {
    if (incoming.length === 0) return current;

    const bySeq = new Map<number, CommandEvent>();
    for (const e of current) bySeq.set(e.seq, e);
    for (const e of incoming) bySeq.set(e.seq, e);

    return [...bySeq.values()].sort((a, b) => a.seq - b.seq);
}

export function lastSeqOf(events: CommandEvent[]): number {
    return events.length > 0 ? events[events.length - 1].seq : 0;
}

export function formatDuration(totalSeconds: number | null | undefined): string {
    if (totalSeconds === null || totalSeconds === undefined) return '—';

    const s = Math.max(0, Math.floor(totalSeconds));
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    const sec = s % 60;

    if (h > 0) return `${h} س ${m} د`;
    if (m > 0) return `${m} د ${sec} ث`;

    return `${sec} ث`;
}

export function formatClock(totalSeconds: number): string {
    const s = Math.max(0, Math.floor(totalSeconds));
    const mm = String(Math.floor(s / 60)).padStart(2, '0');
    const ss = String(s % 60).padStart(2, '0');

    return `${mm}:${ss}`;
}

export function formatDateTime(iso: string | null | undefined): string {
    if (!iso) return '—';

    return new Intl.DateTimeFormat('ar-EG-u-nu-latn', {
        timeZone: 'Africa/Cairo',
        dateStyle: 'medium',
        timeStyle: 'short',
    }).format(new Date(iso));
}

export function formatDiskFree(mb: number | null | undefined): string {
    if (mb === null || mb === undefined) return '—';

    return mb >= 1024 ? `${(mb / 1024).toFixed(1)} جيجابايت` : `${mb} ميجابايت`;
}

/** Seconds since the last heartbeat, or null when the agent never reported. */
export function heartbeatAge(agent: AgentSummary | null | undefined, nowMs: number): number | null {
    if (!agent?.last_heartbeat_at) return null;

    return Math.max(0, (nowMs - new Date(agent.last_heartbeat_at).getTime()) / 1000);
}

export function isHeartbeatStale(agent: AgentSummary | null | undefined, nowMs: number): boolean {
    const age = heartbeatAge(agent, nowMs);

    return age === null || age > STALE_HEARTBEAT_SECONDS || agent?.online === false;
}

export function commandElapsedSeconds(command: CommandSummary, nowMs: number): number {
    const start = new Date(command.started_at ?? command.issued_at ?? nowMs).getTime();
    const end = command.finished_at ? new Date(command.finished_at).getTime() : nowMs;

    return Math.max(0, (end - start) / 1000);
}

/** Who asked for a command: the shop's POS user (protocol 9.3) or the operator. */
export function issuerText(command: Pick<CommandSummary, 'issued_by' | 'issued_by_label'>): string | null {
    return command.issued_by_label ? `من نظام نقاط البيع: ${command.issued_by_label}` : command.issued_by;
}
