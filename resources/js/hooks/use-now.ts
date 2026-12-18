import { useEffect, useState } from 'react';

/**
 * Ticking "now" in milliseconds, corrected by the server clock so a skewed
 * browser clock does not make heartbeats look stale.
 */
export function useNow(intervalMs = 1000, serverTime?: string): number {
    const [offset] = useState(() => (serverTime ? new Date(serverTime).getTime() - Date.now() : 0));
    const [now, setNow] = useState(() => Date.now() + offset);

    useEffect(() => {
        const id = setInterval(() => setNow(Date.now() + offset), intervalMs);

        return () => clearInterval(id);
    }, [intervalMs, offset]);

    return now;
}
