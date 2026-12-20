import { Badge } from '@/components/ui/badge';
import { COMMAND_STATUS_LABELS } from '@/lib/agent';
import { cn } from '@/lib/utils';
import type { AgentSummary, CommandStatus } from '@/types/agent';

export function AgentBadge({ agent }: { agent: AgentSummary | null | undefined }) {
    if (!agent) {
        return <span className="text-sm text-muted-foreground">لم يُثبَّت</span>;
    }

    return (
        <span className={cn('inline-flex items-center gap-2 text-sm', agent.online ? 'text-ok' : 'text-bad')}>
            <span aria-hidden className={cn('size-2 rounded-full', agent.online ? 'bg-ok' : 'bg-bad')} />
            {agent.online ? 'متصل' : 'غير متصل'}
        </span>
    );
}

const STATUS_CLASSES: Record<CommandStatus, string> = {
    queued: 'bg-amber-100 text-amber-800 dark:bg-amber-950 dark:text-amber-300',
    delivered: 'bg-sky-100 text-sky-800 dark:bg-sky-950 dark:text-sky-300',
    running: 'bg-blue-600 text-white',
    succeeded: 'bg-green-600 text-white',
    failed: 'bg-red-600 text-white',
    rejected: 'bg-red-600 text-white',
    expired: 'bg-zinc-200 text-zinc-700 dark:bg-zinc-800 dark:text-zinc-300',
};

export function CommandStatusBadge({ status, className }: { status: CommandStatus; className?: string }) {
    return (
        <Badge className={cn('border-transparent', STATUS_CLASSES[status], className)}>
            {status === 'running' && <span className="size-1.5 animate-pulse rounded-full bg-white" />}
            {COMMAND_STATUS_LABELS[status]}
        </Badge>
    );
}
