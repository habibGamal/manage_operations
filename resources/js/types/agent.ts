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
    /** the POS user name when the shop's POS asked for it (protocol 9.3) */
    issued_by_label: string | null;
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
    // protocol 8
    full_every_days: number;
    full_hour: number;
    db_name: string | null;
    last_full: { kind: string; id: string; made_at: string | null; size: number } | null;
    next_full_at: string | null;
    full_upload: { kind: string; id: string; chunk: number; chunks: number; percent: number; kbps: number } | null;
    fulls: BackupFullSummary[];
    restores: BackupRestoreSummary[];
    restore_window: { from: string } | null;
    shadow: BackupShadowSummary | null;
    // protocol 9
    alerts: BackupAlertSummary[];
    verify: { last: BackupVerificationSummary | null; history: BackupVerificationSummary[] } | null;
}

export type BackupAlertKey = 'behind' | 'silent' | 'chain' | 'full_copy' | 'verify' | 'shadow';

export interface BackupAlertSummary {
    id: number;
    key: BackupAlertKey;
    title: string;
    detail: string | null;
    started_at: string | null;
}

export type BackupVerificationStatus = 'waiting_shadow' | 'match' | 'mismatch' | 'error';

export interface BackupDifferingTable {
    table: string;
    shop_rows: number | null;
    shadow_rows: number | null;
    shop_crc: number | null;
    shadow_crc: number | null;
}

export interface BackupVerificationSummary {
    id: number;
    command_id: string;
    status: BackupVerificationStatus;
    snapshot_file: string;
    taken_at: string | null;
    checked_at: string | null;
    created_at: string | null;
    duration_ms: number;
    tables_count: number;
    differing: BackupDifferingTable[];
    error: string | null;
}

export type BackupFullStatus = 'uploading' | 'complete' | 'failed';

export interface BackupFullSummary {
    id: string;
    kind: 'db' | 'files';
    status: BackupFullStatus;
    epoch: string;
    size: number;
    raw_size: number;
    chunks: number;
    chunks_received: number;
    binlog_file: string;
    binlog_pos: number;
    gtid_pos: string;
    sha256: string;
    made_at: string | null;
    received_at: string | null;
}

export type BackupRestoreStatus = 'building' | 'ready' | 'failed' | 'sent' | 'restored' | 'expired';

export interface BackupRestoreSummary {
    id: string;
    target_at: string | null;
    backup_full_id: string | null;
    last_seq: number | null;
    size: number | null;
    sha256: string | null;
    status: BackupRestoreStatus;
    error: string | null;
    created_by: string | null;
    created_at: string | null;
    restored_at: string | null;
    downloadable: boolean;
}

export type BackupShadowState = 'off' | 'building' | 'in_sync' | 'behind' | 'error';

export interface BackupShadowSummary {
    enabled: boolean;
    state: BackupShadowState;
    database: string;
    base_full_id: string | null;
    applied_seq: number | null;
    applied_gtid: string | null;
    applied_at: string | null;
    built_at: string | null;
    waiting_pieces: number;
    error: string | null;
}

export interface BackupStatusPayload {
    instance_id: number;
    backup: BackupSummary;
}
