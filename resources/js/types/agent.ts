export type CommandStatus = 'queued' | 'delivered' | 'running' | 'succeeded' | 'failed' | 'rejected' | 'expired';

export interface AgentSummary {
    instance_id: number;
    online: boolean;
    agent_version: string | null;
    hostname: string | null;
    last_heartbeat_at: string | null;
    state: 'idle' | 'busy' | null;
    current_command_id: string | null;
    pos_version: string | null;
    disk_free_mb: number | null;
    mariadb: 'up' | 'down' | null;
    uptime_seconds: number | null;
}

export interface CommandSummary {
    id: string;
    instance_id: number;
    type: 'deploy' | 'ping' | string;
    status: CommandStatus;
    issued_by: string | null;
    issued_at: string | null;
    expires_at: string | null;
    delivered_at: string | null;
    started_at: string | null;
    finished_at: string | null;
    duration_seconds: number | null;
    exit_code: number | null;
    message: string | null;
    pos_version_before: string | null;
    pos_version_after: string | null;
    last_seq: number;
}

export type CommandEventType = 'accepted' | 'step' | 'log' | 'finished';

export interface CommandEvent {
    seq: number;
    type: CommandEventType;
    at: string;
    data: Record<string, unknown>;
}

export interface InstanceRef {
    id: number;
    app_id: string;
    app_name: string;
}

export interface AgentStatusPayload {
    instance_id: number;
    agent: AgentSummary;
}

export interface CommandStatusPayload {
    command: CommandSummary;
}

export interface CommandEventsPayload {
    command_id: string;
    instance_id: number;
    events: CommandEvent[];
    last_seq: number;
}
