import { cn } from '@/lib/utils';
import { type SharedData } from '@/types';
import { Link, usePage } from '@inertiajs/react';
import { type PropsWithChildren } from 'react';

const TABS = [
    { title: 'بيانات الحساب', href: '/settings/profile' },
    { title: 'كلمة المرور', href: '/settings/password' },
];

export default function SettingsLayout({ children }: PropsWithChildren) {
    const { ziggy } = usePage<SharedData>().props;
    const path = new URL(ziggy.location).pathname;

    return (
        <div className="max-w-2xl">
            <h1 className="text-2xl font-semibold">الحساب</h1>

            <nav aria-label="أقسام الحساب" className="mt-5 flex gap-6 border-b">
                {TABS.map((tab) => {
                    const active = path === tab.href;

                    return (
                        <Link
                            key={tab.href}
                            href={tab.href}
                            aria-current={active ? 'page' : undefined}
                            className={cn(
                                '-mb-px border-b-2 pb-2.5 text-sm transition-colors',
                                active
                                    ? 'border-foreground font-medium text-foreground'
                                    : 'border-transparent text-muted-foreground hover:text-foreground',
                            )}
                        >
                            {tab.title}
                        </Link>
                    );
                })}
            </nav>

            <section className="mt-6 rounded-lg border bg-card p-5 sm:p-6">{children}</section>
        </div>
    );
}
