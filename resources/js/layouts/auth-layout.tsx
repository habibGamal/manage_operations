import { AppMark } from '@/components/app-logo';
import { type ReactNode } from 'react';

/*
 * A shop board in the brand's tile language: mostly healthy shops, one that needs attention.
 * It is a motif for the sign-in screen only and shows no real data.
 */
const BOARD = Array.from({ length: 180 }, (_, i) => (i === 67 ? 'y' : 'g')).join('');

export default function AuthLayout({ children, title, description }: { children: ReactNode; title: string; description: string }) {
    return (
        <div className="grid min-h-svh lg:grid-cols-[minmax(0,1fr)_minmax(0,1.1fr)]">
            <div className="flex flex-col px-6 py-8 sm:px-12">
                <div className="flex items-center gap-2.5 text-foreground">
                    <AppMark />
                    <span className="font-semibold">عمليات توربو</span>
                </div>

                <div className="flex flex-1 items-center">
                    <div className="w-full max-w-sm py-12">
                        <h1 className="text-2xl font-semibold">{title}</h1>
                        <p className="mt-1.5 text-muted-foreground">{description}</p>
                        <div className="mt-8">{children}</div>
                    </div>
                </div>
            </div>

            <aside
                aria-hidden="true"
                className="relative hidden overflow-hidden bg-bar text-bar-foreground lg:flex lg:flex-col lg:justify-end lg:p-14"
            >
                <div className="absolute inset-0 grid [grid-template-columns:repeat(auto-fill,minmax(1.75rem,1fr))] content-start gap-2 p-14 opacity-90">
                    {BOARD.split('').map((tile, i) => (
                        <span
                            key={i}
                            className={tile === 'y' ? 'aspect-square rounded-[3px] bg-warn' : 'aspect-square rounded-[3px] bg-white/[0.07]'}
                        />
                    ))}
                </div>
                <div className="relative max-w-md bg-bar pt-6">
                    <p className="text-[1.65rem] leading-snug font-medium text-white">كل متجر في مربع واحد، والمربع الذي يحتاجك يظهر بلونه.</p>
                    <p className="mt-3 text-bar-foreground/70">الاتصال بالمتاجر، والنسخ الاحتياطي، وتحديث النظام من لوحة واحدة.</p>
                </div>
            </aside>
        </div>
    );
}
