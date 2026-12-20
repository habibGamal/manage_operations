import type { BackupHealthColor, BackupSummary } from '@/types/agent';

export const HEALTH_DOT_CLASSES: Record<BackupHealthColor, string> = {
    green: 'bg-ok',
    yellow: 'bg-warn',
    red: 'bg-bad',
    grey: 'bg-off',
};

export const HEALTH_TEXT_CLASSES: Record<BackupHealthColor, string> = {
    green: 'text-ok',
    yellow: 'text-warn',
    red: 'text-bad',
    grey: 'text-muted-foreground',
};

export const BACKUP_INTERVALS = [15, 30, 60] as const;

export const INTERVAL_LABELS: Record<number, string> = {
    15: 'كل 15 دقيقة',
    30: 'كل 30 دقيقة',
    60: 'كل ساعة',
};

export const BACKUP_STATE_LABELS: Record<string, string> = {
    off: 'متوقف',
    needs_restart: 'بانتظار إعادة تشغيل قاعدة البيانات',
    active: 'يعمل',
    error: 'خطأ في النسخ الاحتياطي',
    chain_mismatch: 'عدم تطابق سلسلة النسخ، يلزم تفعيل جديد',
};

/** Arabic count phrase: 1 دقيقة، 2 دقيقتان، 3-10 دقائق، 11+ دقيقة. */
function plural(n: number, one: string, two: string, few: string, many: string): string {
    if (n === 1) return one;
    if (n === 2) return two;

    return n >= 3 && n <= 10 ? `${n} ${few}` : `${n} ${many}`;
}

/** «منذ 3 دقائق» style relative time (Modern Standard Arabic). */
export function formatAgo(iso: string | null | undefined, nowMs: number): string {
    if (!iso) return '—';

    const seconds = Math.max(0, (nowMs - new Date(iso).getTime()) / 1000);

    if (seconds < 60) return 'منذ لحظات';

    const minutes = Math.floor(seconds / 60);
    if (minutes < 60) return `منذ ${plural(minutes, 'دقيقة', 'دقيقتين', 'دقائق', 'دقيقة')}`;

    const hours = Math.floor(minutes / 60);
    if (hours < 24) return `منذ ${plural(hours, 'ساعة', 'ساعتين', 'ساعات', 'ساعة')}`;

    const days = Math.floor(hours / 24);

    return `منذ ${plural(days, 'يوم', 'يومين', 'أيام', 'يومًا')}`;
}

/** «منذ 3 دقائق» from a whole number of minutes. */
export function formatAgoMinutes(minutes: number): string {
    return minutes < 1 ? 'منذ لحظات' : `منذ ${plural(Math.floor(minutes), 'دقيقة', 'دقيقتين', 'دقائق', 'دقيقة')}`;
}

export function formatBytes(bytes: number | null | undefined): string {
    if (bytes === null || bytes === undefined) return '—';
    if (bytes < 1024) return `${bytes} بايت`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} كيلوبايت`;
    if (bytes < 1024 * 1024 * 1024) return `${(bytes / 1024 / 1024).toFixed(1)} ميجابايت`;

    return `${(bytes / 1024 / 1024 / 1024).toFixed(2)} جيجابايت`;
}

export function formatSpeed(kbps: number): string {
    return kbps >= 1024 ? `${(kbps / 1024).toFixed(1)} ميجابايت/ث` : `${kbps} كيلوبايت/ث`;
}

/** Time of the newest stored piece, falling back to what the agent last confirmed. */
export function lastPieceAt(b: BackupSummary): string | null {
    return b.last_piece_at ?? b.last_confirmed_at;
}

export function lastPieceSeq(b: BackupSummary): number | null {
    return b.last_seq > 0 ? b.last_seq : b.last_confirmed_seq;
}

/** One-line status for the shops table. */
export function backupShortText(b: BackupSummary | null | undefined, nowMs: number): string {
    if (!b || !b.has_agent) return 'لا يوجد وكيل';
    if (!b.enabled) return 'متوقف';

    switch (b.reason) {
        case 'agent_offline':
            return 'المتجر غير متصل';
        case 'needs_restart':
            return 'بانتظار إعادة تشغيل قاعدة البيانات';
        case 'error':
            return 'خطأ في النسخ الاحتياطي';
        case 'chain_mismatch':
            return 'عدم تطابق سلسلة النسخ';
        case 'no_report':
            return 'بانتظار تقرير المتجر';
        case 'not_applied':
            return 'بانتظار تطبيق التفعيل في المتجر';
        case 'waiting_first_piece':
            return 'بانتظار أول نسخة';
    }

    const ago = formatAgo(lastPieceAt(b), nowMs);
    const base = b.reason === 'overdue' && !lastPieceAt(b) ? 'لا توجد نسخ منذ التفعيل' : `آخر نسخة ${ago}`;

    if (b.current_upload) return `${base} · جارٍ الرفع ${b.current_upload.percent}٪`;
    if (b.waiting_pieces > 0) return `${base} · ${b.waiting_pieces} بانتظار الرفع`;

    return base;
}

export const FULL_KIND_LABELS: Record<string, string> = { db: 'قاعدة البيانات', files: 'الملفات' };

export const FULL_STATUS_LABELS: Record<string, string> = { uploading: 'قيد الرفع', complete: 'مكتملة', failed: 'فاشلة' };

export const SHADOW_STATE_LABELS: Record<string, string> = {
    off: 'متوقفة',
    building: 'قيد البناء',
    in_sync: 'مطابقة للمتجر',
    behind: 'متأخرة عن المتجر',
    error: 'خطأ',
};

export const RESTORE_STATUS_LABELS: Record<string, string> = {
    building: 'قيد البناء',
    ready: 'جاهز',
    failed: 'فشل',
    sent: 'أُرسل إلى المتجر',
    restored: 'تمت الاستعادة',
    expired: 'انتهت صلاحية الملف',
};

/** `datetime-local` value (yyyy-MM-ddTHH:mm) of an instant, as Cairo wall time. */
export function toCairoInput(iso: string | Date): string {
    const parts = new Intl.DateTimeFormat('en-CA', {
        timeZone: 'Africa/Cairo',
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        hourCycle: 'h23',
    }).formatToParts(new Date(iso));
    const get = (t: string) => parts.find((p) => p.type === t)?.value ?? '00';

    return `${get('year')}-${get('month')}-${get('day')}T${get('hour')}:${get('minute')}`;
}

export const VERIFY_STATUS_LABELS: Record<string, string> = {
    waiting_shadow: 'بانتظار وصول قاعدة الظل إلى نقطة المقارنة',
    match: 'مطابقة تامة',
    mismatch: 'يوجد اختلاف',
    error: 'تعذّر الفحص',
};

export const VERIFY_STATUS_CLASSES: Record<string, string> = {
    waiting_shadow: 'text-warn',
    match: 'text-ok',
    mismatch: 'text-bad',
    error: 'text-bad',
};
