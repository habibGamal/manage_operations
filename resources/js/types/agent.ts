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

export type BackupHealthColor = 'green' | 'yellow' | 'red' | 'grey';

export type BackupAgentState = 'off' | 'needs_restart' | 'active' | 'error' | 'chain_mismatch';

export interface BackupPieceSummary {
    id: number;
    epoch: string;
    seq: number;
    binlog_file: string;
    gtid_from: string;
    gtid_to: string;
    /** compressed bytes as uploaded */
    size: number;
    /** bytes before compression */
    raw_size: number;
    sha256: string;
    received_at: string | null;
}

export interface BackupSummary {
    instance_id: number;
    health: BackupHealthColor;
    reason: string;
    enabled: boolean;
    interval_minutes: number;
    epoch: string | null;
    agent_online: boolean;
    has_agent: boolean;
    state: BackupAgentState | string | null;
    last_seq: number;
    last_piece_at: string | null;
    last_confirmed_seq: number | null;
    last_confirmed_at: string | null;
    waiting_pieces: number;
    oldest_waiting_minutes: number;
    current_upload: { seq: number; percent: number; kbps: number } | null;
    binlog_file: string | null;
    binlog_disk_mb: number | null;
    last_error: string | null;
    latest_piece: BackupPieceSummary | null;
}

export interface BackupStatusPayload {
    instance_id: number;
    backup: BackupSummary;
}
