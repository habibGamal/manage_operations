import { Badge } from '@/components/ui/badge';
import { COMMAND_STATUS_LABELS } from '@/lib/agent';
import { cn } from '@/lib/utils';
import type { AgentSummary, CommandStatus } from '@/types/agent';

export function AgentBadge({ agent }: { agent: AgentSummary | null | undefined }) {
    if (!agent) {
        return (
            <Badge variant="outline" className="text-muted-foreground">
                لم يُثبَّت
            </Badge>
        );
    }

    return agent.online ? (
        <Badge className="bg-green-600 text-white">
            <span className="size-1.5 animate-pulse rounded-full bg-white" />
            متصل
        </Badge>
    ) : (
        <Badge variant="outline" className="border-red-300 text-red-600">
            غير متصل
        </Badge>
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
