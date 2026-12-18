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
];
