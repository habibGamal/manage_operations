import { DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator } from '@/components/ui/dropdown-menu';
import { type User } from '@/types';
import { Link, router } from '@inertiajs/react';
import { LogOut, UserRound } from 'lucide-react';

export function UserMenuContent({ user }: { user: User }) {
    return (
        <>
            <DropdownMenuLabel className="font-normal">
                <div className="grid text-sm leading-tight">
                    <span className="truncate font-medium">{user.name}</span>
                    <span className="data truncate text-start text-muted-foreground">{user.email}</span>
                </div>
            </DropdownMenuLabel>
            <DropdownMenuSeparator />
            <DropdownMenuItem asChild>
                <Link className="w-full" href={route('profile.edit')}>
                    <UserRound />
                    الحساب
                </Link>
            </DropdownMenuItem>
            <DropdownMenuItem asChild>
                <Link className="w-full" method="post" href={route('logout')} as="button" onClick={() => router.flushAll()}>
                    <LogOut />
                    تسجيل الخروج
                </Link>
            </DropdownMenuItem>
        </>
    );
}
