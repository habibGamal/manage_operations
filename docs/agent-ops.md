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

### Operator accounts

There is no public sign-up page. Create an operator account (or set a new password for an existing one) on the
server:

```bash
php artisan user:create someone@example.com --name="Someone"   # asks for the password
```

`/` opens the login page for guests and the shops list for signed-in users. «تذكرني على هذا الجهاز» (checked by
default) keeps the user signed in for about 400 days with Laravel's remember cookie, even after the session
(`SESSION_LIFETIME`, minutes) ends. A form submitted from a page left open past the session lifetime no longer
shows "419 Page Expired": the page reloads with a notice and the remember cookie signs the user back in.
Logging out from one browser signs out every remembered browser of that account (Laravel rotates the token).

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
| `POST /backup/fulls`, `PUT /backup/fulls/{id}/chunks/{n}`, `POST /backup/fulls/{id}/complete`, `GET /backup/fulls/{id}` | resumable full copy upload in 8 MiB chunks (section 9.1) |
| `GET /backup/restores/{id}/download` | the restore file, `Range` supported (section 9.5) |
| `POST /backup/requests` | the shop's POS asks for `enable` / `disable` / `now` / `verify` (section 10.3) |

Web UI: `/app-instances` (agent badge, bulk update), `/app-instances/{id}` (agent card and history),
`/app-instances/{id}/commands/{command}` (live terminal), `/agent-commands/bulk?ids[]=...` (bulk progress).

Broadcast events (private channels `operations` and `instances.{id}`, any signed-in user): 
`AgentStatusUpdated`, `BackupStatusUpdated`, `CommandStatusChanged`, `CommandEventsAppended` (batches are chunked below 8 KB).

## 7. Cloud backup (protocol v1.1)

Server side of [agent-protocol.md](agent-protocol.md) section 7: the agent ships closed MariaDB binlog files
("pieces") every 15, 30 or 60 minutes; manage_operations stores them and checks the hash chain.
Section 9 covers the protocol v1.2 parts: full copies, the shadow database, restore and retention.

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

Pieces only, estimate about 1 to 1.5 GB per busy shop for 4 weeks of history. Add up to 4 compressed `db`
dumps and 4 `files` archives per shop (section 9.4) and a few restore files (kept 3 days). `backup:prune`
keeps this bounded, but watch `df -h` on the storage volume and monitor it with the usual disk alerts.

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
* Full copy upload answers `413`: raise nginx `client_max_body_size` to at least 16m on `/api/agent/v1/backup/` (section 9.1).
* The shadow panel shows an error: the text is the first 1200 characters of the MariaDB / `mariadb-binlog` stderr. Fix the cause (grants, missing binary), then press «إعادة بناء» or wait for the next piece, which retries from the failed piece.
* The shadow panel stays on «قيد البناء» or pieces never apply: the `backup` queue worker is not running (section 9.3).

## 9. Full copies, shadow database and restore (protocol v1.2)

Server side of [agent-protocol.md](agent-protocol.md) section 8.

### 9.1 Full copies

The agent uploads a `db` dump and a `files` archive in 8 MiB chunks:
`POST /backup/fulls` (create or resume), `PUT /backup/fulls/{id}/chunks/{n}` (raw body, header
`X-Chunk-Sha256`), `POST /backup/fulls/{id}/complete` (joins the chunks, checks the whole SHA-256),
`GET /backup/fulls/{id}` (what was received). Errors: `409 wrong_epoch`, `409 chunk_conflict`,
`409 missing_chunks` (with the list), `422 sha_mismatch` (the copy becomes `failed`), `422 bad_chunk_size`, `404`.

* Storage: chunks in `{root}/{app_id}/{epoch}/fulls/{id}/chunks/`, the joined file at
  `{root}/{app_id}/{epoch}/fulls/{made_at:Ymd-His}-{kind}-{id}.{sql.gz|tar.gz}`; the chunk folder is deleted after joining.
* Limits: `AGENT_BACKUP_MAX_FULL_MB` (default 51200) for a copy, `AGENT_BACKUP_MAX_CHUNK_MB` (default 16) per chunk.
* `backup.enable` always sends `full_every_days` (7) and `full_hour` (3); `GET /backup/head` returns them and
  they are stored on `backup_settings`. The shop page has the button «نسخة كاملة الآن»
  (`backup.full_now`, `{"kinds":["db","files"]}`). The command finishes when the upload has started; progress, the last copy
  and the next full copy time come from the heartbeat `backup` object (protocol 8.5) and are pushed live.

nginx and PHP: a chunk body is 8 MiB, which is close to PHP's default `post_max_size` (8M). The app skips Laravel's
`ValidatePostSize` check on `api/agent/v1/backup/*` (`ValidatePostSizeExceptAgentUploads`), the bodies are not forms. Still set:

```nginx
location /api/agent/v1/backup/ {
    client_max_body_size 16m;       # one 8 MiB chunk (pieces: see section 7, up to AGENT_BACKUP_MAX_PIECE_MB)
    client_body_timeout 300s;
    fastcgi_read_timeout 300s;
    try_files $uri /index.php?$query_string;
}
```

If pieces and chunks share this location, keep the larger limit from section 7 (300M) or split the location in two
(`location ~ ^/api/agent/v1/backup/pieces/` with 300M, the rest with 16m). PHP side: `post_max_size` and
`upload_max_filesize` do not matter for these raw bodies (set `post_max_size = 16M` anyway to be safe with other
middleware), `max_execution_time` / `request_terminate_timeout` of 300 s, `memory_limit` normal (chunks are streamed to disk).

### 9.2 Shadow database

A live copy of each shop's database on the VPS MariaDB, named `shadow_{app_id}` (lower-cased, anything outside
`[a-z0-9_]` becomes `_`). It is **off** while `SHADOW_DB_USERNAME` is empty; the shop page then says so.

```dotenv
SHADOW_DB_HOST=127.0.0.1
SHADOW_DB_PORT=3306
SHADOW_DB_SOCKET=                  # optional, wins over host/port
SHADOW_DB_USERNAME=shadow
SHADOW_DB_PASSWORD=<secret>
BACKUP_MARIADB_BIN=mariadb
BACKUP_MARIADB_BINLOG_BIN=mariadb-binlog
```

Create the user once, as MariaDB root. `BINLOG REPLAY` and `SUPER` are needed to replay `BINLOG` statements.
`BINLOG ADMIN` is needed for `SET SESSION sql_log_bin=0`, which keeps the replay out of the VPS binary log: since
MariaDB 11.x, `SUPER` no longer covers it, and without it every shadow command fails with
`ERROR 1227 ... you need (at least one of) the BINLOG ADMIN privilege(s)`.

```sql
CREATE USER 'shadow'@'127.0.0.1' IDENTIFIED BY '<secret>';
GRANT ALL PRIVILEGES ON `shadow\_%`.* TO 'shadow'@'127.0.0.1';
GRANT BINLOG REPLAY, BINLOG ADMIN, SUPER ON *.* TO 'shadow'@'127.0.0.1';
```

The `mariadb` and `mariadb-binlog` clients must be installed on the VPS (package `mariadb-client`), plus `gzip` and `bash`.
The password is passed in `MYSQL_PWD`, never on the command line.

#### When the VPS database is MySQL, not MariaDB

The shadow database must be MariaDB: MySQL cannot replay MariaDB binlogs. If the VPS already runs MySQL (or Percona)
for other sites, do not install the `mariadb-server` or `mariadb-client` packages next to it, because they conflict with
the MySQL packages. Run a separate MariaDB instead, which leaves the existing database untouched:

1. Unpack the official MariaDB LTS `linux-systemd-x86_64` tarball into its own folder (for example `/opt/mariadb`) and
   check its SHA-256.
2. Give it its own system user, data folder, config file, socket and port (for example `127.0.0.1:3307`), and its own
   systemd service that starts `mariadbd --defaults-file=<its config>`. Keep `skip-log-bin` and a small
   `innodb_buffer_pool_size` (256M is plenty).
3. Create the `shadow` user there with the grants above, and set `SHADOW_DB_PORT=3307`.
4. MariaDB clients also read `/etc/mysql/*.cnf`, and MySQL-only options there (such as `ssl-mode`) make them exit with
   `unknown variable`. Point the app at small wrappers that skip those files, for example
   `/opt/mariadb-shadow/bin/mariadb-binlog`:

   ```sh
   #!/bin/sh
   exec /opt/mariadb/bin/mariadb-binlog --no-defaults "$@"
   ```

   and the same for `mariadb`. Then set `BACKUP_MARIADB_BIN` and `BACKUP_MARIADB_BINLOG_BIN` to the wrapper paths.

Restore files are built with `mariadb-binlog` too, so they need the same wrapper even when the shadow database is off.

Jobs, both on queue `backup`, one at a time per shop (cache lock `backup-shadow:{id}`, so use a lock-capable cache such as
`database` or `redis`):

* `ShadowRebuild`: queued when a `db` copy completes or when the operator presses «إعادة بناء». Drops and recreates the
  database, imports the newest complete `db` copy (`gzip -dc | mariadb`), then runs Apply.
* `ShadowApply`: queued after each stored piece (once the shadow was built). Replays pieces in order with
  `mariadb-binlog --rewrite-db='turbo_db->shadow_x'` (`--start-position` only for the copy's first file). On an error it
  stops, saves the text and the state becomes `error`; the next run retries from the same piece.

States: `off`, `building`, `in_sync`, `behind`, `error` (stored on `backup_settings`, broadcast as `BackupStatusUpdated`).
The source name is the heartbeat `db_name` (default `turbo_db`).

### 9.3 Queue worker for `backup`

Shadow and restore jobs can run for minutes to hours, so give them their own worker (supervisor):

```ini
[program:ops-queue-backup]
command=php /var/www/manage_operations/artisan queue:work --queue=backup --timeout=14400 --tries=1 --sleep=3
autostart=true
autorestart=true
stopwaitsecs=14400
```

`retry_after` of the connection (`config/queue.php`) must be larger than the job timeout (for example 14500 for the
`database` connection) or a long job is started twice. After a deploy run `supervisorctl restart ops-queue-backup`.

### 9.4 Retention: `php artisan backup:prune`

Scheduled daily at 04:30 (needs the scheduler of section 5). Per shop it keeps the newest 4 complete `db` copies (over all
epochs) and the newest 4 complete `files` copies and deletes older rows and files. Then it deletes the pieces no kept `db` copy
needs: every piece of an epoch with no kept `db` copy (except the current epoch and an epoch whose first copy is still
uploading), and in an epoch that has one, the pieces whose `binlog_file` sorts before the oldest kept copy's file. Nothing is
deleted while the shop has no complete `db` copy. Also deleted: `uploading` copies with no new chunk for 48 hours, and restore files older
than 3 days (the row stays, status `expired`).

### 9.5 Restore

On the shop page choose «آخر نسخة» or a time (Cairo time, between the oldest kept `db` copy and now). The `BuildRestoreFile` job
(queue `backup`) writes `{root}/{app_id}/restores/{id}.sql.gz`: a header comment, the newest complete `db` copy made before
the target, then `mariadb-binlog` output of each following piece with `--stop-datetime` (run with `TZ=Africa/Cairo`). The file
imports with `gzip -dc file | mariadb turbo_db`. Signed-in users download it from the page; the agent downloads it from
`GET /api/agent/v1/backup/restores/{id}/download` (resumable with `Range`).

«استعادة إلى المتجر» asks the operator to type the shop name, then sends the signed command `backup.restore`
`{restore_id, size, sha256}`. The shop makes a safety dump, imports the file and starts a new epoch whose id is the command id; when the
command finishes `succeeded` the server sets the same epoch on `backup_settings` and marks the restore `restored`. After a
failure the restore returns to `ready` and can be sent again. Only one `backup.restore` can be active per shop.

Heads-up: the shadow database follows the epoch of its base copy; after a restore the first `db` copy of the new epoch triggers
a rebuild by itself.

## 10. Nightly check, alerts and POS requests (protocol v1.3)

Server side of [agent-protocol.md](agent-protocol.md) section 9.

### 10.1 Nightly check (`backup:verify`)

Proves every night that the shadow database holds exactly the shop's data. Needs the shadow database (section 9.2) and the
`backup` queue worker (section 9.3).

* `php artisan backup:verify` is scheduled daily at `BACKUP_VERIFY_HOUR` (default `2`), timezone `Africa/Cairo`. It issues the
  signed command `backup.verify` to every active shop whose backup state is `active` and whose shadow is built (`in_sync`,
  `behind` or `building`). The command is valid for **12 hours**, because shops often switch the PC off at night; it runs when the
  PC comes back. A shop with a `backup.verify` still waiting gets no second one.
* The button «فحص الآن» on the backup card issues the same command at any time (it needs backup on and the shadow on).
* The agent answers in `finished.data.verify` (snapshot file, per-table rows and CRC). The server stores it in
  `backup_verifications` with the status `waiting_shadow` and queues `ShadowApply`.
* The comparison runs inside `ShadowApply`, under the per-shop lock, at exactly the snapshot file: before the piece whose
  `binlog_file` equals `snapshot_file` is applied, and also when that piece is not stored yet but the piece before it is applied.
  It reads the shadow's tables in **one consistent-snapshot transaction** with the same fingerprint expression as the agent
  (`App\Services\Backup\TableFingerprint`, which must stay identical to `agent/README.md`). Result: `match`, `mismatch`
  (with the differing tables: rows and CRC on both sides, a table on one side only counts) or `error`.
* A check becomes `error` when: its snapshot is older than the shadow's base copy; the backup epoch changed; the shadow is in
  error; the shadow already passed the snapshot; the fingerprint query fails; or it waited more than 24 hours.
* The backup card shows the last check, the differing tables and a 14-day history. Updates arrive live (`BackupStatusUpdated`).

Notes: both sides use `utf8mb4` text and UTC for `TIMESTAMP` columns (the server sets `time_zone='+00:00'` and removes
`NO_BACKSLASH_ESCAPES` in its session), so a shop VM that is not on UTC needs its agent to do the same. A shop and a shadow on
different MariaDB major versions can print floats differently and show up as a mismatch.

### 10.2 Alerts and e-mail (`backup:alerts`)

`php artisan backup:alerts` runs every 5 minutes (scheduler, section 5). Settings in `.env`:

```dotenv
BACKUP_ALERT_EMAILS=owner@example.com,ops@example.com   # empty = alerts only appear on the page
BACKUP_ALERT_SILENT_HOURS=12                            # a shop silent for longer raises `silent`
MAIL_MAILER=smtp                                        # the normal Laravel mailer (MAIL_HOST, MAIL_PORT, MAIL_USERNAME, ...)
MAIL_FROM_ADDRESS=ops@example.com
```

Test the mail once with `php artisan tinker` (`Mail::raw('test', fn ($m) => $m->to('you@example.com')->subject('test'))`).

| key | raised when | recovered when |
| --- | --- | --- |
| `behind` | no piece for more than the red threshold (2 x interval + 30 minutes, at least 2 hours) while the agent is online | a piece is stored |
| `silent` | no heartbeat for more than `BACKUP_ALERT_SILENT_HOURS` | a heartbeat arrives |
| `chain` | agent state `chain_mismatch` or `error` for more than 30 minutes | state `active` |
| `full_copy` | no complete `db` copy for more than `full_every_days + 1` days | a copy completes |
| `verify` | the latest check is `mismatch` or `error` (at once) | a later check is `match` |
| `shadow` | shadow state `error` for more than 30 minutes | shadow `in_sync` or `behind` |

One mail (Arabic: shop, problem, since when, link to the shop page) when a problem starts and one «تمت المعالجة» mail when it ends,
nothing in between. State lives in `backup_alerts` (`started_at`, `notified_at`, `resolved_at`). A mail that fails to send is
retried at the next run. Without recipients, alerts are still stored and shown: open alerts are listed at the top of the backup
card and a red number badge appears next to the shop's backup status in the shops list. When backup is switched off for a shop its
open alerts are closed without a mail.

### 10.3 Requests from the shop's POS

`POST /api/agent/v1/backup/requests` (agent key) with `{"action": "enable|disable|now|verify", "interval_minutes": 30, "by": "POS user"}`
runs the same `BackupManager` method as the web button, so epochs and signed commands are still created only by the server.

* `201 {"command_id": "…"}`; `409 {"error":"busy"}` when the same command is still queued or delivered; `422` for a bad action
  or interval (`interval_minutes` must be 15, 30 or 60; it defaults to the shop's current interval). `now` and `verify` also answer
  `422` (`backup_not_enabled`, `shadow_off`) when backup or the shadow is off.
* `enable` keeps the shop's `full_every_days` and `full_hour`.
* `by` is saved in `agent_commands.issued_by_label` and shown in the command history as «من نظام نقاط البيع: <name>».
* `GET /backup/head` also returns `last_verify` (`at`, `status`, `mismatched_tables` as a list of table names) or `null`.

Troubleshooting: a check stays «بانتظار وصول قاعدة الظل» when the `backup` worker is stopped or the piece before the snapshot has
not arrived (press «نسخ الآن» on the shop); after 24 hours it becomes an error. A `mismatch` that repeats on the same tables after
«إعادة بناء» points to a real difference (or a time zone / MariaDB version difference, see the notes in 10.1).
