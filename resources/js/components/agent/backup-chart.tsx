import { formatBytes } from '@/lib/backup';
import type { BackupPieceSummary } from '@/types/agent';
import { useMemo } from 'react';

const DAY_MS = 24 * 3600 * 1000;
const W = 720;
const H = 120;
const PAD_TOP = 8;
const PAD_BOTTOM = 22;
const BAR_W = 5;

const clock = new Intl.DateTimeFormat('ar-EG-u-nu-latn', { timeZone: 'Africa/Cairo', hour: '2-digit', minute: '2-digit', hour12: false });

/**
 * Piece sizes over the last 24 hours as plain SVG. The horizontal axis is time, so a missed
 * piece shows as an empty stretch (tinted red when it is longer than two intervals).
 */
export function BackupChart({
    pieces,
    nowMs,
    intervalMinutes,
    enabled,
}: {
    pieces: BackupPieceSummary[];
    nowMs: number;
    intervalMinutes: number;
    enabled: boolean;
}) {
    const start = nowMs - DAY_MS;

    const { bars, gaps, max } = useMemo(() => {
        const inWindow = pieces
            .filter((p) => p.received_at && new Date(p.received_at).getTime() >= start)
            .map((p) => ({ piece: p, t: new Date(p.received_at as string).getTime() }))
            .sort((a, b) => a.t - b.t);

        const maxSize = Math.max(1, ...inWindow.map((b) => b.piece.size));
        const xOf = (t: number) => ((t - start) / DAY_MS) * (W - BAR_W);
        const limit = Math.max(2 * intervalMinutes, 5) * 60 * 1000;

        const gapList: { x: number; width: number; minutes: number }[] = [];
        for (let i = 1; i < inWindow.length; i++) {
            const delta = inWindow[i].t - inWindow[i - 1].t;
            if (delta > limit) gapList.push({ x: xOf(inWindow[i - 1].t) + BAR_W, width: xOf(inWindow[i].t) - xOf(inWindow[i - 1].t) - BAR_W, minutes: Math.round(delta / 60000) });
        }
        const last = inWindow[inWindow.length - 1];
        if (enabled && last && nowMs - last.t > limit) {
            gapList.push({ x: xOf(last.t) + BAR_W, width: xOf(nowMs) - xOf(last.t), minutes: Math.round((nowMs - last.t) / 60000) });
        }

        return {
            max: maxSize,
            gaps: gapList,
            bars: inWindow.map(({ piece, t }) => {
                const h = Math.max(2, (piece.size / maxSize) * (H - PAD_TOP - PAD_BOTTOM));

                return { piece, x: xOf(t), h };
            }),
        };
    }, [pieces, start, nowMs, intervalMinutes, enabled]);

    const ticks = Array.from({ length: 7 }, (_, i) => start + (i * DAY_MS) / 6);
    const baseline = H - PAD_BOTTOM;

    return (
        <div dir="ltr" className="w-full overflow-x-auto">
            <svg viewBox={`0 0 ${W} ${H}`} className="h-36 w-full min-w-[480px]" role="img" aria-label="أحجام النسخ خلال آخر 24 ساعة">
                {gaps.map((g, i) => (
                    <rect key={i} x={g.x} y={PAD_TOP} width={Math.max(0, g.width)} height={baseline - PAD_TOP} className="fill-red-500/15">
                        <title>{`فجوة ${g.minutes} دقيقة بلا نسخ`}</title>
                    </rect>
                ))}
                <line x1={0} x2={W} y1={baseline} y2={baseline} className="stroke-border" />
                {bars.map(({ piece, x, h }) => (
                    <rect key={piece.id} x={x} y={baseline - h} width={BAR_W} height={h} rx={1} className="fill-blue-500">
                        <title>{`#${piece.seq} · ${formatBytes(piece.size)} · ${clock.format(new Date(piece.received_at as string))}`}</title>
                    </rect>
                ))}
                {ticks.map((t, i) => (
                    <text key={i} x={Math.min(W - 14, Math.max(14, ((t - start) / DAY_MS) * W))} y={H - 6} textAnchor="middle" className="fill-muted-foreground text-[10px]">
                        {clock.format(new Date(t))}
                    </text>
                ))}
                <text x={4} y={PAD_TOP + 8} className="fill-muted-foreground text-[10px]">
                    {formatBytes(max)}
                </text>
            </svg>
        </div>
    );
}
