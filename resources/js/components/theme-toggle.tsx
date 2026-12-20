import { useAppearance, type Appearance } from '@/hooks/use-appearance';
import { Monitor, Moon, Sun } from 'lucide-react';

const NEXT: Record<Appearance, Appearance> = { system: 'light', light: 'dark', dark: 'system' };
const LABELS: Record<Appearance, string> = { system: 'المظهر: حسب الجهاز', light: 'المظهر: فاتح', dark: 'المظهر: داكن' };
const ICONS = { system: Monitor, light: Sun, dark: Moon };

/** One button that cycles device → light → dark. */
export function ThemeToggle({ className }: { className?: string }) {
    const { appearance, updateAppearance } = useAppearance();
    const Icon = ICONS[appearance];

    return (
        <button
            type="button"
            onClick={() => updateAppearance(NEXT[appearance])}
            title={LABELS[appearance]}
            aria-label={LABELS[appearance]}
            className={className}
        >
            <Icon className="size-4" />
        </button>
    );
}
