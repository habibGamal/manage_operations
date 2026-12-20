import type { AgentSummary, BackupSummary } from '@/types/agent';

export type Tone = 'ok' | 'warn' | 'bad' | 'off';

export interface ShopHealth {
    tone: Tone;
    /** Short reason shown in tooltips and the "needs attention" filter. */
    label: string;
}

/**
 * One verdict per shop for the fleet strip and the row rail: the worst of agent presence and backup health.
 * Order matters: a shop that is offline is "bad" even if its last backup was fine.
 */
export function shopHealth(input: {
    is_active: boolean;
    agent: AgentSummary | null;
    backup: BackupSummary | null | undefined;
    /** Shops without the agent: whether the old status check answered in the last 5 minutes. */
    legacy_online?: boolean;
    legacy_pinged?: boolean;
}): ShopHealth {
    const { is_active, agent, backup } = input;

    if (!is_active) return { tone: 'off', label: 'غير نشط' };
    if (!agent) {
        if (input.legacy_online) return { tone: 'ok', label: 'يعمل (بلا وكيل)' };
        if (input.legacy_pinged) return { tone: 'bad', label: 'لا يستجيب' };

        return { tone: 'off', label: 'الوكيل غير مثبّت' };
    }
    if (!agent.online) return { tone: 'bad', label: 'غير متصل' };
    if (agent.mariadb === 'down') return { tone: 'bad', label: 'قاعدة البيانات متوقفة' };
    if (backup?.health === 'red') return { tone: 'bad', label: 'النسخ الاحتياطي متعطل' };
    if (backup?.health === 'yellow') return { tone: 'warn', label: 'النسخ الاحتياطي يحتاج انتباهًا' };

    return { tone: 'ok', label: 'يعمل' };
}

export const TONE_BG: Record<Tone, string> = {
    ok: 'bg-ok',
    warn: 'bg-warn',
    bad: 'bg-bad',
    off: 'bg-off/45',
};

export const TONE_TEXT: Record<Tone, string> = {
    ok: 'text-ok',
    warn: 'text-warn',
    bad: 'text-bad',
    off: 'text-muted-foreground',
};
