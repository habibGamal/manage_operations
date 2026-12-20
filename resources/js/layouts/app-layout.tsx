import AppLogo from '@/components/app-logo';
import { ThemeToggle } from '@/components/theme-toggle';
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from '@/components/ui/dropdown-menu';
import { UserAvatar } from '@/components/user-info';
import { UserMenuContent } from '@/components/user-menu-content';
import { useFlashToasts } from '@/hooks/use-flash-toasts';
import { cn } from '@/lib/utils';
import { type BreadcrumbItem, type SharedData } from '@/types';
import { Link, usePage } from '@inertiajs/react';
import { ChevronLeft } from 'lucide-react';
import { type ReactNode, useEffect, useState } from 'react';
import { Toaster } from 'sonner';

interface AppLayoutProps {
    children: ReactNode;
    breadcrumbs?: BreadcrumbItem[];
}

const NAV = [
    { title: 'المتاجر', href: '/app-instances', match: ['/app-instances', '/agent-commands'] },
    { title: 'الحساب', href: '/settings/profile', match: ['/settings'] },
];

export default function AppLayout({ children, breadcrumbs = [] }: AppLayoutProps) {
    const { auth, ziggy } = usePage<SharedData>().props;
    const path = new URL(ziggy.location).pathname;

    useFlashToasts();
    const dark = useIsDark();

    return (
        <div className="flex min-h-screen flex-col">
            <header className="bg-bar text-bar-foreground dark:border-b">
                <div className="mx-auto flex h-14 w-full max-w-[1400px] items-center gap-4 px-4 sm:gap-8 sm:px-6">
                    <Link href="/app-instances" className="rounded-sm text-white">
                        <AppLogo />
                    </Link>

                    <nav aria-label="القائمة الرئيسية" className="flex h-full items-stretch gap-1">
                        {NAV.map((item) => {
                            const active = item.match.some((m) => path.startsWith(m));

                            return (
                                <Link
                                    key={item.href}
                                    href={item.href}
                                    aria-current={active ? 'page' : undefined}
                                    className={cn(
                                        'relative flex items-center px-3 text-sm transition-colors hover:text-white',
                                        active ? 'font-medium text-white' : 'text-bar-foreground/75',
                                        active && 'after:absolute after:inset-x-3 after:bottom-0 after:h-0.5 after:rounded-full after:bg-ok',
                                    )}
                                >
                                    {item.title}
                                </Link>
                            );
                        })}
                    </nav>

                    <div className="ms-auto flex items-center gap-1">
                        <ThemeToggle className="flex size-9 items-center justify-center rounded-md text-bar-foreground/80 hover:bg-white/8 hover:text-white" />
                        <DropdownMenu>
                            <DropdownMenuTrigger className="flex items-center gap-2 rounded-md py-1 ps-1 pe-2 text-sm hover:bg-white/8">
                                <UserAvatar user={auth.user} />
                                <span className="hidden max-w-40 truncate sm:inline">{auth.user.name}</span>
                            </DropdownMenuTrigger>
                            <DropdownMenuContent align="end" className="w-60">
                                <UserMenuContent user={auth.user} />
                            </DropdownMenuContent>
                        </DropdownMenu>
                    </div>
                </div>
            </header>

            <main className="mx-auto w-full max-w-[1400px] flex-1 px-4 py-6 sm:px-6 sm:py-8">
                {breadcrumbs.length > 1 && (
                    <nav aria-label="مسار الصفحة" className="mb-3 flex flex-wrap items-center gap-1 text-sm text-muted-foreground">
                        {breadcrumbs.map((crumb, i) => {
                            const last = i === breadcrumbs.length - 1;

                            return (
                                <span key={i} className="flex items-center gap-1">
                                    {last ? (
                                        <span className="text-foreground" aria-current="page">
                                            {crumb.title}
                                        </span>
                                    ) : (
                                        <Link href={crumb.href} className="hover:text-foreground hover:underline">
                                            {crumb.title}
                                        </Link>
                                    )}
                                    {!last && <ChevronLeft className="size-3.5" aria-hidden />}
                                </span>
                            );
                        })}
                    </nav>
                )}
                {children}
            </main>

            <Toaster
                dir="rtl"
                position="bottom-left"
                theme={dark ? 'dark' : 'light'}
                closeButton
                toastOptions={{
                    style: { fontFamily: 'inherit' },
                    classNames: {
                        toast: '!bg-card !text-card-foreground !border-border !shadow-md',
                        description: '!text-muted-foreground',
                        closeButton: '!bg-card !text-muted-foreground !border-border',
                        success: '[&_[data-icon]]:!text-ok',
                        error: '!border-bad/40 [&_[data-icon]]:!text-bad',
                        warning: '[&_[data-icon]]:!text-warn',
                        info: '[&_[data-icon]]:!text-signal',
                    },
                }}
            />
        </div>
    );
}

/** Follows the `dark` class on <html>, which the theme button and the device setting both drive. */
function useIsDark() {
    const [dark, setDark] = useState(() => typeof document !== 'undefined' && document.documentElement.classList.contains('dark'));

    useEffect(() => {
        const html = document.documentElement;
        const observer = new MutationObserver(() => setDark(html.classList.contains('dark')));
        observer.observe(html, { attributes: true, attributeFilter: ['class'] });

        return () => observer.disconnect();
    }, []);

    return dark;
}
