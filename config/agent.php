<?php

return [
    // Absolute path of the Ed25519 secret key (base64). Defaults to storage/app/private/agent-signing.key.
    'signing_key_path' => env('AGENT_SIGNING_KEY_PATH'),

    'heartbeat_seconds' => 60,
    'busy_heartbeat_seconds' => 5,
    'poll_seconds' => 2,

    // How long a queued command stays valid.
    'command_ttl_seconds' => 600,
    // A delivered command without an `accepted` event goes back to the queue after this long.
    'redeliver_after_seconds' => 60,
    // A running command with no event for this long is failed (deploy timeout is 30 minutes).
    'running_stale_seconds' => 2700,

    // Where backup pieces are stored: {root}/{app_id}/{epoch}/pieces/{seq:08d}-{binlog_file}.gz
    'backup_root' => env('AGENT_BACKUP_ROOT', storage_path('app/private/backups')),
    // Largest accepted compressed piece (MB). Bigger uploads are refused with 413.
    'backup_max_piece_mb' => (int) env('AGENT_BACKUP_MAX_PIECE_MB', 256),

    // Largest accepted full copy (MB) and chunk (MiB). Chunks are 8 MiB in protocol 8.4.
    'backup_max_full_mb' => (int) env('AGENT_BACKUP_MAX_FULL_MB', 51200),
    'backup_max_chunk_mb' => (int) env('AGENT_BACKUP_MAX_CHUNK_MB', 16),

    // Shadow database on the VPS MariaDB (protocol 8.7). Off while `username` is empty.
    'shadow' => [
        'host' => env('SHADOW_DB_HOST', '127.0.0.1'),
        'port' => (int) env('SHADOW_DB_PORT', 3306),
        'socket' => env('SHADOW_DB_SOCKET'),
        'username' => env('SHADOW_DB_USERNAME'),
        'password' => env('SHADOW_DB_PASSWORD'),
        'mariadb_bin' => env('BACKUP_MARIADB_BIN', 'mariadb'),
        'mariadb_binlog_bin' => env('BACKUP_MARIADB_BINLOG_BIN', 'mariadb-binlog'),
        // Seconds a single import / replay may run.
        'timeout' => (int) env('SHADOW_TIMEOUT_SECONDS', 7200),
    ],

    // Nightly check and alerts (protocol 9).
    'backup' => [
        // Hour (Africa/Cairo) at which `backup:verify` asks every shop for its table fingerprints.
        'verify_hour' => (int) env('BACKUP_VERIFY_HOUR', 2),
        // A verify command waits this long for a shop that is switched off at night.
        'verify_ttl_seconds' => 12 * 3600,
        // Comma separated e-mail addresses for backup alerts; empty = alerts are only shown on the page.
        'alert_emails' => env('BACKUP_ALERT_EMAILS', ''),
        // A shop with no heartbeat for longer than this raises the `silent` alert.
        'alert_silent_hours' => (int) env('BACKUP_ALERT_SILENT_HOURS', 12),
    ],
];
