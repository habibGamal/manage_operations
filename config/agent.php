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
];
