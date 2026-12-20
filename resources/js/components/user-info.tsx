import { Avatar, AvatarFallback } from '@/components/ui/avatar';
import { useInitials } from '@/hooks/use-initials';
import { type User } from '@/types';

export function UserAvatar({ user }: { user: User }) {
    const getInitials = useInitials();

    return (
        <Avatar className="size-7 rounded-full">
            <AvatarFallback className="bg-white/12 text-xs font-medium text-bar-foreground">{getInitials(user.name)}</AvatarFallback>
        </Avatar>
    );
}
