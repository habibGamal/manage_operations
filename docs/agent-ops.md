# turbo-agent: operating manage_operations (server side)

Implements the server half of [agent-protocol.md](agent-protocol.md): enrollment, heartbeat, signed
commands, live output over WebSockets (Laravel Reverb).

## 1. One-time setup

```bash
composer install --no-dev -o
npm ci && npm run build        # needs the VITE_REVERB_* variables below at build time
php artisan migrate --force
php artisan agent:keys         # Ed25519 key pair -> storage/app/private/agent-signing.key
```

* `agent:keys` refuses to overwrite an existing key. `--force` replaces it: every agent then rejects
  commands signed with the new key until it re-enrolls (re-enrolling happens automatically on a 401, or run
  `turbo-agent enroll` on the shop). Back the key file up; never commit it.
* The public key is handed to each agent at enrollment (`command_public_key`).

## 2. Environment variables

```dotenv
BROADCAST_CONNECTION=reverb

REVERB_APP_ID=turbo-ops            # any string
REVERB_APP_KEY=<random>            # php -r 'echo bin2hex(random_bytes(16));'
REVERB_APP_SECRET=<random>
REVERB_HOST=ops.example.com        # public host the browser connects to
REVERB_PORT=443                    # public port (443 behind nginx TLS)
REVERB_SCHEME=https
REVERB_SERVER_HOST=127.0.0.1       # where the Reverb process listens
REVERB_SERVER_PORT=8080

VITE_REVERB_APP_KEY="${REVERB_APP_KEY}"
VITE_REVERB_HOST="${REVERB_HOST}"
VITE_REVERB_PORT="${REVERB_PORT}"
VITE_REVERB_SCHEME="${REVERB_SCHEME}"

CACHE_STORE=database               # enrollment nonces and the scheduler lock live in the cache
AGENT_SIGNING_KEY_PATH=            # optional, defaults to storage/app/private/agent-signing.key
```

`VITE_*` values are baked into the JavaScript at `npm run build`; rebuild after changing them.
Broadcasting failures never break the agent API (they are logged), but the live pages then fall back to
polling every 3 seconds.

## 3. Reverb process under supervisor

`/etc/supervisor/conf.d/reverb.conf`:

```ini
[program:reverb]
command=php /var/www/manage_operations/artisan reverb:start --host=127.0.0.1 --port=8080
directory=/var/www/manage_operations
user=www-data
autostart=true
autorestart=true
stopwaitsecs=10
minfds=10000
redirect_stderr=true
stdout_logfile=/var/log/supervisor/reverb.log
```

```bash
supervisorctl reread && supervisorctl update && supervisorctl start reverb
php artisan reverb:restart     # after every deploy, so the new code is loaded
```

Raise the open-file limit (`minfds`, or `ulimit -n`) if many browsers connect.

## 4. nginx WebSocket proxy

Inside the existing `server { ... }` block of the site (TLS terminates in nginx):

```nginx
location /app {
    proxy_http_version 1.1;
    proxy_set_header Host $http_host;
    proxy_set_header Scheme $scheme;
    proxy_set_header SERVER_PORT $server_port;
    proxy_set_header REMOTE_ADDR $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "Upgrade";
    proxy_read_timeout 3600s;
    proxy_pass http://127.0.0.1:8080;
}

location /apps {
    # server-to-server publish API used by Laravel's broadcaster
    proxy_set_header Host $http_host;
    proxy_pass http://127.0.0.1:8080;
}
```

Laravel itself talks to Reverb through `REVERB_HOST/PORT/SCHEME`; when those point to the public
hostname the `/apps` location above is what it hits. If you prefer, point the server side at
`127.0.0.1:8080` with `http` by setting the `broadcasting.connections.reverb.options` accordingly.

## 5. Scheduler

`routes/console.php` registers `agent-maintenance` every minute. It:

* requeues commands that were delivered but never accepted within 60 s,
* marks queued commands past `expires_at` as `expired`,
* fails `running` commands that have been silent for 45 minutes,
* announces agents with no heartbeat for 90 s as offline (`AgentStatusUpdated`, plus `BackupStatusUpdated` when the shop has backup on),
* re-evaluates the backup light of every shop with backup on and broadcasts the ones that changed colour.

Make sure cron runs it:

```cron
* * * * * cd /var/www/manage_operations && php artisan schedule:run >> /dev/null 2>&1
```

## 6. API at a glance

All under `/api/agent/v1` (JSON, Bearer agent key except `/enroll`). Rate limits: 600 requests a minute
per agent key, 20 enrollments a minute per IP.

| Endpoint | Purpose |
| --- | --- |
| `POST /enroll` | HMAC with `management_secret_key`, 300 s clock skew, nonce kept 10 minutes. Returns a new agent key (only its sha256 is stored) and the public key |
| `POST /heartbeat` | stores the status payload, broadcasts `AgentStatusUpdated` |
| `GET /commands/next` | `204` or a signed `{payload, signature}` envelope; marks the command `delivered` |
| `POST /commands/{id}/events` | idempotent per `seq`; drives `running` / `succeeded` / `failed` / `rejected` |
| `GET /backup/head` | the server's view of the current backup epoch (section 7) |
| `PUT /backup/pieces/{seq}` | uploads one gzip-compressed binlog piece as a raw body (section 7) |

Web UI: `/app-instances` (agent badge, bulk update), `/app-instances/{id}` (agent card and history),
`/app-instances/{id}/commands/{command}` (live terminal), `/agent-commands/bulk?ids[]=...` (bulk progress).

Broadcast events (private channels `operations` and `instances.{id}`, any signed-in user): 
`AgentStatusUpdated`, `BackupStatusUpdated`, `CommandStatusChanged`, `CommandEventsAppended` (batches are chunked below 8 KB).

## 7. Cloud backup (protocol v1.1)

Server side of [agent-protocol.md](agent-protocol.md) section 7: the agent ships closed MariaDB binlog files
("pieces") every 15, 30 or 60 minutes; manage_operations stores them and checks the hash chain.
Full copies, restore and the shadow database are not built yet, so for now only pieces exist.

### Storage

* Root: `config('agent.backup_root')`, env `AGENT_BACKUP_ROOT`, default `storage/app/private/backups`.
* Layout: `{root}/{app_id}/{epoch}/pieces/{seq:08d}-{binlog_file}.gz`. The upload is written to
  `{root}/{app_id}/.tmp/` first and renamed, so a half-received piece is never visible. `binlog_file` must
  match `^[A-Za-z0-9._-]+$` (no leading dot) and `app_id` is sanitised before it becomes a folder name.
* The ledger lives in the database: `backup_settings` (one row per shop: `enabled`, `interval_minutes`,
  `epoch` = id of the last `backup.enable` command, `health`) and `backup_pieces` (unique per
  `app_instance_id, epoch, seq`, with `sha256`, `chain`, GTID range, sizes and the relative `path`).
* Max piece size: `AGENT_BACKUP_MAX_PIECE_MB` (default 256). Larger bodies get `413 {"error":"too_large"}`.
  The body is streamed from `php://input` to a temp file while it is hashed, so PHP memory stays flat.
* Back this folder up like the database: it is the only copy of the shop's history on the server.

### Disk sizing

Pieces only, estimate about 1 to 1.5 GB per busy shop for 4 weeks of history. Once full copies exist (next
step) add one compressed dump per shop per retention window. Nothing is deleted automatically yet; watch
`df -h` on the storage volume and monitor it with the usual disk alerts.

### nginx and PHP

Pieces can reach tens of megabytes (a 64 MB binlog compresses to well under that), and the agent sends the
raw bytes with `PUT`, so raise the body limit for this path only:

```nginx
location /api/agent/v1/backup/ {
    client_max_body_size 300M;      # a little above AGENT_BACKUP_MAX_PIECE_MB
    client_body_timeout 300s;       # slow shop uplinks
    fastcgi_read_timeout 300s;      # use proxy_read_timeout when proxying instead of FastCGI
    try_files $uri /index.php?$query_string;
}
```

Keep the default limit for the rest of the API. The raw `PUT` body is not a form upload, so PHP's
`post_max_size`, `upload_max_filesize` and `max_file_uploads` do not apply. What does matter: PHP-FPM
`request_terminate_timeout` and `max_execution_time` (set 300 s or more for this route, or globally),
nginx `fastcgi_read_timeout` / `proxy_read_timeout`, and enough free disk in the temp location. PHP
`memory_limit` can stay at its normal value because the body is copied in 1 MB chunks.

### Health light

`App\Services\Backup\BackupHealth` turns the heartbeat `backup` object and the stored pieces into a colour
(shown on the shops table and the shop page, pushed live as `BackupStatusUpdated`):

| colour | when |
| --- | --- |
| grey | backup switched off |
| green | state `active` and the last stored piece is under 45 minutes old |
| yellow | last piece 45 minutes to 2 hours old; or state `needs_restart`; or pieces waiting for more than 45 minutes; or no piece yet after enabling; or the agent has not applied the command |
| red | last piece older than 2 hours; or agent silent for more than 10 minutes while backup is on; or state `error` / `chain_mismatch` |

The scheduler (`agent-maintenance`, every minute) re-evaluates every enabled shop and broadcasts only when the
colour changed, so a green light turns yellow and red even when nothing arrives from the shop. The stored
colour is `backup_settings.health`.

### Operator actions

The shop page switches backup on and off (`POST /app-instances/{id}/backup/enable|disable`, signed commands
`backup.enable` / `backup.disable`), runs `backup.now` and `backup.apply_config` ("restart the database
now", shown only for state `needs_restart`, with a warning that the POS stops for a few seconds).
Enabling sets `epoch` to the new command id on the server straight away; the interval can only be changed by
switching backup off and on again, because every `backup.enable` starts a new epoch.

## 8. Troubleshooting

* Browser shows "الاتصال المباشر غير متاح": check `supervisorctl status reverb`, the nginx `/app` block and
  that the `VITE_REVERB_*` values were present at build time.
* `403` on `/broadcasting/auth`: the session expired, sign in again.
* Agent gets `401` right after a key rotation: expected, it re-enrolls automatically.
* Backup upload answers `409 wrong_epoch`: the shop uses an old epoch; it re-reads `GET /backup/head` and follows
  the server. `409 chain_mismatch` / `gtid_gap` mean pieces are missing or reordered: switch backup off and on
  to start a new epoch.
* Backup uploads fail with `413`: raise nginx `client_max_body_size` (and `AGENT_BACKUP_MAX_PIECE_MB` if needed).
* Tests: `php artisan test` (sqlite in-memory, `BROADCAST_CONNECTION=null`).
