import { formatDateTime } from '@/lib/agent';
import { formatAgo } from '@/lib/backup';
import type { BackupAlertSummary } from '@/types/agent';
import { BellRing } from 'lucide-react';

/** Open backup alerts (agent-protocol 9.4), shown at the top of the backup card. */
export function BackupAlerts({ alerts, nowMs }: { alerts: BackupAlertSummary[]; nowMs: number }) {
    if (alerts.length === 0) return null;

    return (
        <div role="alert" className="space-y-2 rounded-md border border-red-300 bg-red-50 p-3 text-sm text-red-900 dark:border-red-900 dark:bg-red-950 dark:text-red-200">
            <div className="flex items-center gap-2 font-medium">
                <BellRing className="size-4" />
                {alerts.length === 1 ? 'تنبيه مفتوح' : `${alerts.length} تنبيهات مفتوحة`}
            </div>
            <ul className="space-y-1.5">
                {alerts.map((a) => (
                    <li key={a.id}>
                        <span className="font-medium">{a.title}</span>
                        <span className="text-xs opacity-80">
                            {' '}
                            · منذ {formatDateTime(a.started_at)} ({formatAgo(a.started_at, nowMs)})
                        </span>
                        {a.detail && <p className="text-xs opacity-90">{a.detail}</p>}
                    </li>
                ))}
            </ul>
        </div>
    );
}

/** Small red badge with the number of open alerts, for the shops list. */
export function AlertBadge({ count }: { count: number }) {
    if (count === 0) return null;

    return (
        <span
            title={count === 1 ? 'تنبيه مفتوح في النسخ الاحتياطي' : `${count} تنبيهات مفتوحة في النسخ الاحتياطي`}
            className="inline-flex min-w-5 items-center justify-center rounded-full bg-bad px-1.5 text-xs font-medium text-white"
        >
            {count}
        </span>
    );
}
