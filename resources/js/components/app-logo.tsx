import { cn } from '@/lib/utils';

/** The fleet mark: four shop tiles, one lit. The same tile language is used by the fleet strip on the shops page. */
export function AppMark({ className }: { className?: string }) {
    return (
        <svg viewBox="0 0 20 20" aria-hidden="true" className={cn('size-5 shrink-0', className)}>
            <rect x="1" y="1" width="8" height="8" rx="1.5" className="fill-ok" />
            <rect x="11" y="1" width="8" height="8" rx="1.5" fill="currentColor" opacity="0.85" />
            <rect x="1" y="11" width="8" height="8" rx="1.5" fill="currentColor" opacity="0.85" />
            <rect x="11" y="11" width="8" height="8" rx="1.5" fill="currentColor" opacity="0.85" />
        </svg>
    );
}

export default function AppLogo({ className }: { className?: string }) {
    return (
        <span className={cn('flex items-center gap-2.5', className)}>
            <AppMark />
            <span className="text-[0.95rem] leading-none font-semibold whitespace-nowrap">عمليات توربو</span>
        </span>
    );
}
