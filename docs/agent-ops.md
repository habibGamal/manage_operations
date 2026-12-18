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
* announces agents with no heartbeat for 90 s as offline (`AgentStatusUpdated`).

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

Web UI: `/app-instances` (agent badge, bulk update), `/app-instances/{id}` (agent card and history),
`/app-instances/{id}/commands/{command}` (live terminal), `/agent-commands/bulk?ids[]=...` (bulk progress).

Broadcast events (private channels `operations` and `instances.{id}`, any signed-in user): 
`AgentStatusUpdated`, `CommandStatusChanged`, `CommandEventsAppended` (batches are chunked below 8 KB).

## 7. Troubleshooting

* Browser shows "الاتصال المباشر غير متاح": check `supervisorctl status reverb`, the nginx `/app` block and
  that the `VITE_REVERB_*` values were present at build time.
* `403` on `/broadcasting/auth`: the session expired, sign in again.
* Agent gets `401` right after a key rotation: expected, it re-enrolls automatically.
* Tests: `php artisan test` (sqlite in-memory, `BROADCAST_CONNECTION=null`).
