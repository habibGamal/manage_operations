import { AlertBadge } from '@/components/agent/backup-alerts';
import { backupShortText, HEALTH_DOT_CLASSES, HEALTH_TEXT_CLASSES } from '@/lib/backup';
import { cn } from '@/lib/utils';
import type { BackupHealthColor, BackupSummary } from '@/types/agent';

const HEALTH_LABELS: Record<BackupHealthColor, string> = {
    green: 'سليم',
    yellow: 'يحتاج انتباهًا',
    red: 'متعطل',
    grey: 'متوقف',
};

export function HealthDot({ health, pulse, className }: { health: BackupHealthColor; pulse?: boolean; className?: string }) {
    return (
        <span
            role="img"
            aria-label={HEALTH_LABELS[health]}
            title={HEALTH_LABELS[health]}
            className={cn('inline-block size-2.5 shrink-0 rounded-full', HEALTH_DOT_CLASSES[health], pulse && 'animate-pulse', className)}
        />
    );
}

/** Coloured dot plus a short status line, used in the shops table. */
export function BackupIndicator({ backup, nowMs }: { backup: BackupSummary | null | undefined; nowMs: number }) {
    const health: BackupHealthColor = backup?.health ?? 'grey';

    return (
        <div className="flex items-center gap-2">
            <HealthDot health={health} pulse={Boolean(backup?.current_upload)} />
            <span className={cn('text-sm', HEALTH_TEXT_CLASSES[health])}>{backupShortText(backup, nowMs)}</span>
            <AlertBadge count={backup?.alerts?.length ?? 0} />
        </div>
    );
}
