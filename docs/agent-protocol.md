# Turbo Agent protocol (v1)

Contract between **manage_operations** (Laravel 12, on the VPS) and **turbo-agent** (Go, one per shop VM).
Both sides MUST follow this file. Change it first, then both implementations.

## Roles

- **turbo-agent** runs as root on each shop VM (Alpine 3.22, OpenRC, MariaDB 11.4 socket only, POS at
  `/var/www/turbo_restaurant`, Laravel app at `/var/www/turbo_restaurant/larament`, PHP-FPM user `nobody`).
- It only makes outbound HTTPS requests to manage_operations. manage_operations never connects to the agent.
- Step 1 scope: enrollment, heartbeat, command polling, signed commands, the `deploy` command with live
  output. Backup endpoints come later and are not part of v1.

Base URL: `{OPS_URL}/api/agent/v1` where `OPS_URL` is `MANAGE_OPERATIONS_URL` from the POS `.env`.
All bodies are JSON (`Content-Type: application/json`), UTF-8. Times are RFC 3339 UTC strings.

## 1. Enrollment (zero touch)

The POS `.env` already holds `APP_ID`, `MANAGEMENT_SECRET_KEY` and `MANAGE_OPERATIONS_URL`, and
manage_operations already stores `app_id` + `management_secret_key` in `app_instances`
(written by the POS command `app:register-with-management`). The agent proves it runs on that POS by
signing with the shared management secret.

`POST /enroll`

```json
{
  "app_id": "nemis",
  "timestamp": 1797595794,
  "nonce": "b3f1c0e2a9d84d6f",
  "signature": "<hex HMAC-SHA256(key = MANAGEMENT_SECRET_KEY, msg = app_id + \"\\n\" + timestamp + \"\\n\" + nonce)>",
  "hostname": "turbo-pos",
  "agent_version": "0.1.0"
}
```

Server rules: instance with that `app_id` must exist and be active; `|now - timestamp| <= 300 s`;
`hash_equals` on the signature; nonce not reused within 10 minutes (cache). On success it creates or
replaces the instance's agent credentials (a new random key; only `sha256(key)` is stored).

`200`:

```json
{
  "agent_key": "<64+ random chars, shown once>",
  "instance": { "app_id": "nemis", "app_name": "فرع النميس" },
  "command_public_key": "<base64 Ed25519 public key, 32 bytes>",
  "heartbeat_seconds": 60,
  "busy_heartbeat_seconds": 5,
  "poll_seconds": 2
}
```

Errors: `401 {"error":"invalid_signature"}`, `404 {"error":"unknown_instance"}`, `422` validation.

The agent saves everything in `/etc/turbo-agent/config.json` (mode 0600). Every later request sends
`Authorization: Bearer <agent_key>` and `X-Agent-Version: <version>`. A `401` on any later request means
the key was revoked: the agent re-enrolls (same procedure) and retries.

## 2. Heartbeat

`POST /heartbeat` every `heartbeat_seconds` when idle, every `busy_heartbeat_seconds` while a command runs.

```json
{
  "agent_version": "0.1.0",
  "state": "idle",
  "current_command_id": null,
  "pos_version": "9a8be4be",
  "disk_free_mb": 64512,
  "mariadb": "up",
  "uptime_seconds": 1388520,
  "backup": { "enabled": false }
}
```

`state`: `idle` | `busy`. `mariadb`: `up` | `down` (agent runs `mariadb-admin ping` or connects to the socket).
`200 {"ok": true, "server_time": "2026-12-18T14:00:00Z"}`.

Server stores the payload and `last_heartbeat_at` on the agent record and broadcasts `AgentStatusUpdated`.
An agent is **online** when its last heartbeat is under 90 s old.

## 3. Commands

### Fetch

`GET /commands/next` every `poll_seconds` while idle (the agent runs one command at a time and does not
poll while busy).

- `204` no command.
- `200` a signed envelope:

```json
{
  "payload": "<base64 of the exact payload JSON bytes>",
  "signature": "<base64 Ed25519 detached signature over those payload bytes>"
}
```

Decoded payload:

```json
{
  "id": "9f1d6c1e-6d3a-4a52-9a0e-2f4b1c7d8e90",
  "app_id": "nemis",
  "type": "deploy",
  "args": {},
  "issued_at": "2026-12-18T14:00:00Z",
  "expires_at": "2026-12-18T14:10:00Z"
}
```

Server: returns the oldest `queued` command of this instance whose `expires_at` is in the future, marks it
`delivered` with `delivered_at`. A `delivered` command with no `accepted` event within 60 s goes back to
`queued` (so a lost response is retried). Queued commands past `expires_at` become `expired`.

Agent MUST reject (finish with status `rejected`) when: the signature does not verify with
`command_public_key`; `app_id` is not its own; `expires_at` passed; the `id` was already executed
(keep the last 500 ids in `/var/lib/turbo-agent/seen.json`); `type` unknown.
A command that fails signature verification is reported with `rejected` and never executed.

Command types in v1:

| type | args | what the agent does |
| --- | --- | --- |
| `deploy` | `{}` | The POS update, see section 5 |
| `ping` | `{}` | Emits `accepted`, one `log` line `pong`, `finished` succeeded. For testing the channel |

### Events

`POST /commands/{id}/events`, sent about once a second while a command runs (batch everything buffered),
and immediately for `accepted` and `finished`.

```json
{
  "events": [
    { "seq": 1, "type": "accepted", "at": "2026-12-18T14:00:01Z", "data": {} },
    { "seq": 2, "type": "step", "at": "...", "data": { "key": "composer", "label": "Installing PHP packages", "status": "started" } },
    { "seq": 3, "type": "log", "at": "...", "data": { "stream": "stdout", "line": "Installing dependencies from lock file" } },
    { "seq": 9, "type": "finished", "at": "...", "data": { "status": "succeeded", "exit_code": 0, "duration_ms": 245000, "message": "", "pos_version_before": "9a8be4be", "pos_version_after": "c3b31f5" } }
  ]
}
```

- `seq` starts at 1 and increases by 1 per command. The server stores each `(command_id, seq)` once and
  ignores duplicates, so a batch can be resent safely.
- `type`: `accepted` | `step` | `log` | `finished`.
- `step.status`: `started` | `done` | `failed` | `skipped`.
- `log.stream`: `stdout` | `stderr` | `agent` (agent's own notes). Lines longer than 4000 bytes are cut.
- `finished.status`: `succeeded` | `failed` | `rejected`.

`200 {"ok": true, "last_seq": 9}` (highest seq stored). Unknown command or another instance's
command → `404`.

Server command status: `queued` → `delivered` → `running` (on `accepted`) → `succeeded` | `failed` |
`rejected` (on `finished`); also `expired`. On each stored batch the server broadcasts
`CommandEventsAppended` and, when status changes, `CommandStatusChanged`.

### Offline

The agent appends every event to `/var/lib/turbo-agent/outbox/<command-id>.jsonl` before sending and
deletes the file once `last_seq` covers it. If manage_operations is unreachable the command keeps running;
events are sent when the connection returns, oldest first. On agent restart, leftover outbox files are
sent before polling for new commands.

## 4. Signing keys

manage_operations has one Ed25519 key pair (`sodium_crypto_sign_keypair`), created by
`php artisan agent:keys` into `storage/app/private/agent-signing.key` (base64 secret key) and never
leaves the server. Its public key is returned at enrollment.

## 5. The `deploy` command

Run by the agent as root, with a 30 minute overall timeout. Each item is a step event (`key`, label).

1. `backup` — skipped in v1 (`status: skipped`, until the backup feature exists).
2. `maintenance_on` — `php artisan down` run as user `nobody` in the Laravel folder.
3. `pull` — `git -C /var/www/turbo_restaurant reset --hard` then `git -C /var/www/turbo_restaurant pull`.
   Record `pos_version_before` (`git describe --tags --always`) before this step.
4. `deploy_sh` — copy `larament/deploy.sh` (as it is after the pull) to a temp file and run it with
   `/bin/sh <temp>` and env `TURBO_AGENT=1`. stdout/stderr become `log` events line by line.
   A line `::step:: <key> <label words>` printed by deploy.sh is not logged: it marks the previous
   deploy.sh sub-step `done` and starts a new step with that key and label.
   Non-zero exit → the current step `failed`.
5. `maintenance_off` — `php artisan up` as `nobody`. Always runs, also after a failure.
6. `health` — `php artisan --version` must exit 0, and `curl -s -o /dev/null -w '%{http_code}'
   http://127.0.0.1/` must not be 5xx. Record `pos_version_after`.

`finished.status` is `succeeded` only when steps 2–6 all succeed.

After the command finishes and its events are flushed, if `/usr/local/bin/turbo-agent` on disk changed
since the agent started (deploy.sh may have installed a newer one), the agent exits with code 0 so the
OpenRC supervisor restarts it on the new binary.

## 6. Install on the VM

- Binary: `/usr/local/bin/turbo-agent` (static, `CGO_ENABLED=0 GOOS=linux GOARCH=amd64`).
  `turbo-agent version` prints the version. `turbo-agent run` is the service. `turbo-agent enroll`
  enrolls once and exits. `turbo-agent status` prints config (without the key) and last results.
- Service: `/etc/init.d/turbo-agent` (OpenRC, `supervisor=supervise-daemon`, respawn), in runlevel `default`.
- Config `/etc/turbo-agent/config.json` (0600 root), state `/var/lib/turbo-agent/`, log
  `/var/log/turbo-agent.log`.
- The agent reads `MANAGE_OPERATIONS_URL`, `APP_ID`, `MANAGEMENT_SECRET_KEY` from
  `/var/www/turbo_restaurant/larament/.env` when it has no config yet, and enrolls by itself.
  Without `MANAGE_OPERATIONS_URL` it logs a warning every 10 minutes and stays idle.
- `deploy.sh` (POS repo) downloads a pinned agent version, checks its pinned SHA-256, installs it, and
  installs and starts the service if missing. When `TURBO_AGENT=1` it only replaces the binary file and
  does not restart the service.

## 7. Backup (protocol v1.1)

Continuous backup of the POS database `turbo_db` (the name comes from `DB_DATABASE` in the POS `.env`)
by shipping MariaDB binary log files ("pieces"). Only this database is backed up; other databases on
the VM are ignored. Full copies, restore and the shadow database are section 8 (v1.2).

### 7.1 Switching backup on and off

New signed command types (all `args` as listed):

| type | args | what the agent does |
| --- | --- | --- |
| `backup.enable` | `{"interval_minutes": 30}` | Sets `backup.enabled = true` and the interval in its config. Starts a **new epoch** (`epoch` = the command id). If the binary log is not active yet, the state becomes `needs_restart` |
| `backup.disable` | `{}` | Sets `backup.enabled = false`. Stops making pieces. Does not change MariaDB settings |
| `backup.now` | `{}` | Closes the current binlog file and uploads all waiting pieces now (only when `active`) |
| `backup.apply_config` | `{}` | Writes the MariaDB settings (7.2) and restarts MariaDB immediately. Steps: `db_config`, `db_restart`, `db_verify` |

All of them finish `succeeded` with a short `message` (or `failed` with the reason). The new state shows
in the next heartbeat.

### 7.2 MariaDB settings

The agent writes `/etc/my.cnf.d/turbo-backup.cnf`:

```ini
[mariadb]
server_id = 1
log_bin = /var/lib/mysql/binlog
binlog_format = ROW
sync_binlog = 1
binlog_do_db = turbo_db
max_binlog_size = 64M
binlog_expire_logs_seconds = 1209600
```

`binlog_do_db` uses the `DB_DATABASE` value. The settings need a MariaDB restart
(`rc-service mariadb restart`). This happens:

- in `backup.apply_config` (the "restart now" button), or
- automatically during the next `deploy` while backup is enabled and the binary log is not active: a new
  step `db_config` runs after `deploy_sh` and before `maintenance_off` (write file, restart, verify).
  When backup is off or already active, the step is `skipped`.

Note: with `binlog_do_db`, row changes are filtered by the table's database, but DDL (`CREATE`,
`ALTER`, views) is filtered by the session's default database. The POS always connects with
`turbo_db` as its default database, so its migrations are logged; a DDL typed by hand without `USE
turbo_db` is not.

Verify = `SELECT @@log_bin, @@binlog_format, @@sync_binlog` returns `1`, `ROW`, `1`. The agent talks to
MariaDB as root through the local socket with the `mariadb` client (`mariadb -N -B -e '...'`).

### 7.3 Backup states (agent)

`off` (disabled) · `needs_restart` (enabled, binlog not active) · `active` · `error` (last attempt
failed; retried with backoff) · `chain_mismatch` (receipt chain differs; agent stops uploading until a
new epoch is started by `backup.enable`).

### 7.4 Making pieces

While `active`, every `interval_minutes` (and on `backup.now`, and as the `backup` step of `deploy`):

1. `FLUSH BINARY LOGS` closes the current file.
2. `SHOW BINARY LOGS` lists files; every file except the last one is closed.
3. Each closed file not yet acknowledged and created in this epoch is a piece, sent in order. The first
   piece of an epoch is the first file that was opened after the epoch started (the agent runs
   `FLUSH BINARY LOGS` when the epoch starts and remembers the new file name as `epoch_first_file`).
4. `gtid_from` = the GTID list at the start of the file, `gtid_to` = the GTID list at the start of the
   next file. Both come from the `Gtid_list` event (`SHOW BINLOG EVENTS IN '<file>' LIMIT 5`, the `Info`
   column, for example `[0-1-88213]`; an empty list is `[]`). So piece N's `gtid_to` always equals piece
   N+1's `gtid_from`.
5. The file is gzip-compressed into memory or a temp file. `sha256` is the hex SHA-256 of the
   **compressed bytes as uploaded**.

### 7.5 Upload and receipt

`PUT /backup/pieces/{seq}` with the compressed bytes as the body (`Content-Type:
application/octet-stream`) and these headers:

| header | value |
| --- | --- |
| `X-Backup-Epoch` | the epoch id |
| `X-Piece-Sha256` | hex SHA-256 of the body |
| `X-Binlog-File` | for example `binlog.000318` |
| `X-Gtid-From`, `X-Gtid-To` | GTID lists, for example `[0-1-88213]` |
| `X-Raw-Size` | size of the file before compression |
| `X-Prev-Chain` | the agent's chain value after piece `seq - 1` (empty for seq 1) |

`seq` starts at 1 in every epoch.

Server checks, in order:

1. The epoch is the instance's current backup epoch (set when it issued `backup.enable`). Otherwise
   `409 {"error":"wrong_epoch","epoch":"<current>"}`.
2. The body's SHA-256 equals `X-Piece-Sha256`. Otherwise `422 {"error":"sha_mismatch"}`.
3. If `seq` is already stored: same sha → `200` with the same receipt and `"status":"already_stored"`;
   different sha → `409 {"error":"seq_conflict"}`.
4. `seq` = last stored seq + 1. Otherwise `409 {"error":"unexpected_seq","expected_seq":N}`.
5. For seq > 1: `X-Gtid-From` equals the previous piece's `gtid_to`, and `X-Prev-Chain` equals the
   server's chain after seq − 1. Otherwise `409 {"error":"gtid_gap"}` or `409 {"error":"chain_mismatch"}`.

Then it stores the body at `{backup_root}/{app_id}/{epoch}/pieces/{seq:08d}-{binlog_file}.gz`, computes

`chain_seq = hex(sha256(chain_{seq-1} + sha256_seq))` (string concatenation of the two hex strings;
`chain_0` is the empty string),

saves the ledger row and answers `201`:

```json
{ "seq": 247, "sha256": "b41c…", "chain": "9f3a…", "status": "stored", "received_at": "2026-12-18T14:00:06Z" }
```

The agent computes the same chain itself. Equal → the piece is **confirmed**: it records it in its
ledger (`/var/lib/turbo-agent/backup-ledger.json`). Different → state `chain_mismatch`, an `error`
heartbeat and no more uploads.

On `unexpected_seq` the agent asks for the head (7.6). If the server is behind, it resends from the
server's next seq if it still has those files; if it no longer has them, state `error` with the message
"pieces missing, a new epoch is needed".

### 7.6 Head

`GET /backup/head` → `{"enabled": true, "epoch": "…", "interval_minutes": 30, "last_seq": 246,
"last_chain": "…", "last_gtid_to": "[0-1-88213]"}` (`epoch` null when never enabled). The agent calls it on
start and after any 409, and compares with its ledger before sending anything.

`enabled` and `interval_minutes` here are the server's wish; if they differ from the agent's config
(for example a `backup.enable` command was lost), the agent follows the server.

### 7.7 Local clean-up

A binlog file is purged (`PURGE BINARY LOGS TO '<next file>'`) only when it is confirmed **and** older
than 7 days. `binlog_expire_logs_seconds` (14 days) is only a safety net. When a file that is not
confirmed is older than 10 days, the heartbeat `last_error` warns about it.

### 7.8 Heartbeat `backup` object

```json
"backup": {
  "enabled": true,
  "state": "active",
  "epoch": "9f1d6c1e-…",
  "interval_minutes": 30,
  "last_confirmed_seq": 247,
  "last_confirmed_at": "2026-12-18T14:00:06Z",
  "waiting_pieces": 0,
  "oldest_waiting_minutes": 0,
  "current_upload": { "seq": 248, "percent": 60, "kbps": 120 },
  "binlog_file": "binlog.000319",
  "binlog_disk_mb": 220,
  "last_error": null
}
```

`current_upload` is null when nothing is uploading. While uploading, the agent sends the busy
heartbeat (every 5 s).

### 7.9 Deploy integration

- Step `backup` (section 5, step 1): when backup is `active`, run 7.4 and wait up to 120 s for receipts.
  `done` when all pieces are confirmed, `failed` otherwise. A failed `backup` step does **not** stop the
  update and does not make it `failed`; the `finished.message` mentions it. When backup is not active the
  step is `skipped`.
- Step `db_config` (7.2): after `deploy_sh`, before `maintenance_off`.
- If the epoch started while the binary log was not active, `epoch_first_file` is set right after the
  restart that activates it (the agent runs `FLUSH BINARY LOGS` then).

## 8. Full copies, files copy, shadow database and restore (protocol v1.2, agent 0.3.0)

Pieces (section 7) only hold changes. To rebuild a database we also need a starting point: a **full
copy** of `turbo_db`. With one full copy plus every piece after it, the server can rebuild the
database at any moment between that copy and the last piece.

### 8.1 New command args and commands

`backup.enable` takes two more optional args (the server always sends them):

```json
{ "interval_minutes": 30, "full_every_days": 7, "full_hour": 3 }
```

`GET /backup/head` returns `full_every_days` and `full_hour` too; the agent follows the server's values.

| type | args | what the agent does |
| --- | --- | --- |
| `backup.full_now` | `{"kinds": ["db", "files"]}` | Makes and uploads a full copy of each kind now (8.2, 8.3). Finishes `succeeded` when the dump is made and the upload has **started** (the message says so); the upload itself is tracked in the heartbeat |
| `backup.restore` | see 8.8 | Replaces the shop database with a restore file built by the server |

### 8.2 When the agent makes a full copy

While backup is `active`:

- right after a new epoch becomes `active` (the first full copy of the epoch, so the epoch can be
  restored), and
- when the last **completed** `db` full copy of this epoch is older than `full_every_days`, at the first
  cycle that runs at or after `full_hour` o'clock (VM local time), and
- on `backup.full_now`.

Each time it makes both kinds: `db` then `files`. Only one full copy upload runs at a time. Piece cycles
(section 7) keep running while a full copy uploads (the full copy runs in its own goroutine; MariaDB
statements of both are serialised by a mutex; uploads may run at the same time).

### 8.3 Making the copies

`db`: in `/var/lib/turbo-agent/tmp/`:

```
mariadb-dump --single-transaction --flush-logs --master-data=2 --gtid \
  --routines --triggers --events --hex-blob --default-character-set=utf8mb4 turbo_db | gzip > full-<id>.sql.gz
```

(no `--databases`, so the file has no `CREATE DATABASE`/`USE` and can be imported into any database
name). `--flush-logs` with `--master-data` switches to a new binlog file at the moment of the
consistent snapshot, so the copy starts exactly at the beginning of a binlog file. The agent reads the
dump while it is written for:

- `-- CHANGE MASTER TO MASTER_LOG_FILE='binlog.000321', MASTER_LOG_POS=389;` → `binlog_file`, `binlog_pos`
- `-- SET GLOBAL gtid_slave_pos='0-1-88301';` → `gtid_pos` (written as `[0-1-88301]`, `[]` when empty).
  The `CHANGE MASTER` line is in the first 60 lines; real `mariadb-dump` prints the `gtid_slave_pos` line
  near the end of the file, so it is searched in the whole stream.

A dump that fails or lacks these lines is an error (`last_error`, retried at the next cycle).

`files`: `tar -czf files-<id>.tar.gz -C /var/www/turbo_restaurant/larament storage/app storage/logs/shifts`
(missing folders are skipped). `binlog_file`, `binlog_pos`, `gtid_pos` are empty for `files`.

`sha256` = hex SHA-256 of the whole compressed file. `raw_size` = uncompressed size when known (0 for
files). Temp files are deleted after the server confirms the copy (8.4), or when a new copy of the same
kind starts.

### 8.4 Upload in chunks (resumable)

Chunk size 8 MiB (8388608 bytes). Chunks are numbered from 0; every chunk except the last is exactly
the chunk size.

1. `POST /backup/fulls`

   ```json
   { "epoch": "…", "kind": "db", "size": 83886080, "sha256": "…", "chunk_size": 8388608, "chunks": 10,
     "raw_size": 452000000, "binlog_file": "binlog.000321", "binlog_pos": 389, "gtid_pos": "[0-1-88301]",
     "made_at": "2026-12-18T01:00:03Z" }
   ```

   `made_at` = when the dump started (the snapshot moment). Server: wrong epoch → `409
   {"error":"wrong_epoch"}`. Same `(epoch, kind, sha256)` already known → `200` with that copy (resume).
   Otherwise `201`. Body in both cases: `{"id": "<uuid>", "status": "uploading"|"complete", "received_chunks": [0,1,2]}`.
2. `PUT /backup/fulls/{id}/chunks/{n}` body = chunk bytes, header `X-Chunk-Sha256`. `422
   {"error":"sha_mismatch"}`, `422 {"error":"bad_chunk_size"}`, `404` unknown copy / other instance,
   `200 {"n": 3, "status": "stored"|"already_stored"}`. Chunks of different sizes or a second different
   body for the same `n` → `409 {"error":"chunk_conflict"}`.
3. `POST /backup/fulls/{id}/complete` → the server joins the chunks into one file and checks the whole
   SHA-256. `200 {"id": "…", "status": "complete", "sha256": "…", "received_at": "…"}` (also when it was
   already complete). Missing chunks → `409 {"error":"missing_chunks","missing":[4,7]}`. Whole sha
   differs → `422 {"error":"sha_mismatch"}` and the copy becomes `failed` (the agent makes a new one at
   the next chance).
4. `GET /backup/fulls/{id}` → `{"id","kind","status","received_chunks":[…]}`.

The agent keeps `{id, kind, path, sha256, chunks_sent}` in its ledger (`fulls_in_progress`). After a
restart or a network error it calls `GET /backup/fulls/{id}` and sends only missing chunks. When the
temp file is gone it starts a new copy. Chunk retries use the same backoff as pieces. Confirmed copies
go to the ledger `fulls` list (keep the last 10).

Server storage: chunks in `{backup_root}/{app_id}/{epoch}/fulls/{id}/chunks/`, the joined file at
`{backup_root}/{app_id}/{epoch}/fulls/{made_at:Ymd-His}-{kind}-{id}.{sql.gz|tar.gz}`; chunk folder
deleted after joining. An `uploading` copy with no new chunk for 48 h is deleted by `backup:prune`.

### 8.5 Heartbeat additions

```json
"backup": {
  "…": "fields of 7.8",
  "db_name": "turbo_db",
  "last_full": { "kind": "db", "id": "…", "made_at": "…", "size": 83886080 },
  "next_full_at": "2026-12-25T01:00:00Z",
  "full_upload": { "kind": "db", "id": "…", "chunk": 4, "chunks": 10, "percent": 40, "kbps": 300 }
}
```

`full_upload` is null when no full copy is uploading. While it uploads the agent sends the busy
heartbeat (every 5 s).

### 8.6 Retention (server, `php artisan backup:prune`, daily)

Per instance: keep the newest **4 complete `db` copies** (over all epochs) and the newest 4 complete
`files` copies. Delete older copies (rows and files). Then delete pieces that no kept `db` copy needs:
every piece of an epoch with no kept `db` copy, and in an epoch that has one, the pieces whose
`binlog_file` sorts before the oldest kept copy's `binlog_file` in that epoch. Never delete a piece of
the current epoch newer than its oldest kept copy, and never delete anything while the instance has
fewer than one complete `db` copy. Restore files (8.7) older than 3 days are deleted.

### 8.7 Shadow database (server)

A live copy of each shop's database on the VPS MariaDB, named `shadow_{app_id}` (app_id lower-cased,
non `[a-z0-9_]` → `_`). Settings in `config/agent.php` `shadow` (env `SHADOW_DB_HOST`, `SHADOW_DB_PORT`,
`SHADOW_DB_SOCKET`, `SHADOW_DB_USERNAME`, `SHADOW_DB_PASSWORD`, `BACKUP_MARIADB_BIN`,
`BACKUP_MARIADB_BINLOG_BIN`). When `SHADOW_DB_USERNAME` is empty the shadow feature is off and the page
says so. The user needs `ALL` on `` `shadow\_%`.* `` plus `BINLOG REPLAY` and `SUPER` (to replay
`BINLOG` statements and skip writing them to the VPS binlog).

Jobs (queue `backup`, one at a time per instance via a cache lock):

- **Rebuild** (after a `db` copy completes, or the «إعادة بناء» button): drop and create the database,
  import the newest complete `db` copy (`gzip -dc file | mariadb … shadow_x`, with `SET SESSION
  sql_log_bin=0` first), set `base_full_id`, `next_piece` = the first piece of that copy's epoch whose
  `binlog_file` = the copy's `binlog_file`. Then run Apply.
- **Apply** (after each stored piece, and after a rebuild): for each stored piece from `next_piece` on,
  in seq order: decompress to a temp file, `mariadb-binlog --rewrite-db='turbo_db->shadow_x'
  [--start-position=<binlog_pos> only for the copy's own first file] <file> | mariadb shadow_x` (with
  `sql_log_bin=0`). On success advance `applied_seq`, `applied_gtid` (= piece `gtid_to`), `applied_at`.
  On error: state `error`, the error text saved, stop (the next Apply retries from the same piece).
  The source database name is the `db_name` of the last heartbeat (default `turbo_db`).

Shadow state per instance: `off` · `building` · `in_sync` (applied the last stored piece) · `behind`
(pieces waiting) · `error`. Stored on `backup_settings` (or a `backup_shadows` table) and broadcast with
`BackupStatusUpdated`. The nightly comparison with the shop is step 4, not v1.2.

### 8.8 Restore

**Restore file (server).** The user picks a target time (any moment between the oldest kept `db` copy's
`made_at` and the last stored piece) or «آخر نسخة». A job builds
`{backup_root}/{app_id}/restores/{id}.sql.gz`:

1. the newest complete `db` copy with `made_at` ≤ target (same epoch as the pieces used),
2. then for each piece of that epoch from the copy's `binlog_file` on, `mariadb-binlog
   [--start-position=<binlog_pos> for the first file] --stop-datetime='<target in Africa/Cairo>'` (run
   with `TZ=Africa/Cairo`), appended in order, stopping after the first piece whose file time is after
   the target.

Header comment at the top: shop, target time, copy id, pieces used. The file imports with
`gzip -dc file | mariadb turbo_db`. Rows in `backup_restores`: id, instance, target_at, full id, last
seq, size, sha256, status (`building` · `ready` · `failed` · `sent` · `restored`), error, created_by.
Download from the page (signed-in users only). The `files` copy is downloaded as it is.

**Restore to the shop** (`backup.restore`, only from a `ready` restore; the page asks the user to type
the shop name):

```json
{ "restore_id": "…", "size": 123456, "sha256": "…" }
```

Agent steps (each a step event): `backup` (7.9, so nothing is lost) · `maintenance_on` · `download`
(`GET /backup/restores/{id}/download`, agent auth, `Range` resume, sha check) · `safety_dump` (a full
`mariadb-dump` of the current database to `/var/lib/turbo-agent/restore-safety/<time>.sql.gz`, keep
the last 3) · `import` (drop every table and view of the database, then import with `SET SESSION
sql_log_bin=0`) · `maintenance_off` (always) · `health`. After a successful import the agent starts a
**new epoch** by itself (same as `backup.enable` with the current settings, epoch = this command id),
because the old pieces no longer match the database; the server, on `finished succeeded`, sets the
instance's current epoch to the command id too and marks the restore `restored`. The agent uploads
nothing in the new epoch until the server has stored its `finished` event (so the server already knows
the new epoch); its first piece and first full copy follow right after. On failure after
`import` started, the agent imports the safety dump back and reports `failed`.

## 9. Nightly check, POS control and alerts (protocol v1.3, agent 0.4.0)

### 9.1 Nightly check (`backup.verify`)

Goal: prove every night that the server's shadow database (8.7) holds exactly the same data as the
shop. Both sides compute per-table fingerprints **at the same binlog position** and the server compares.

The server issues `backup.verify` `{}` to every instance whose backup is `active` and whose shadow is
on, every night at `verify_hour` (config `agent.backup.verify_hour`, default 2, Africa/Cairo), with an
expiry of **12 hours** (shops often switch the PC off at night; the check then runs when it comes back).
A button «فحص الآن» issues it at any time.

Agent:

1. `FLUSH TABLES WITH READ LOCK` → `START TRANSACTION WITH CONSISTENT SNAPSHOT` → `FLUSH BINARY LOGS`
   → `SHOW MASTER STATUS` (the new file is `snapshot_file`) → `UNLOCK TABLES`. All in one `mariadb`
   session (the agent keeps one client process open and feeds it statements, or runs the whole script
   in one invocation). The lock is held for milliseconds. The snapshot now equals the database state at
   the start of `snapshot_file`.
2. Inside that transaction, for every BASE TABLE of the database (views skipped), ordered by name:
   `SELECT COUNT(*), COALESCE(BIT_XOR(CRC32(CONCAT_WS('#', <every column, each wrapped as
   IFNULL(CAST(col AS CHAR CHARACTER SET utf8mb4), '\N')>))), 0) FROM <table>`; binary/blob columns
   use `HEX(col)` instead of the CAST. Columns in `ORDINAL_POSITION` order.
3. `COMMIT`. The closed file before `snapshot_file` becomes a normal piece (7.4) at the next cycle; the
   agent runs that cycle right away.
4. Finish the command `succeeded` with `finished.data.verify`:

```json
{ "snapshot_file": "binlog.000412", "taken_at": "2026-12-19T00:00:04Z", "duration_ms": 8300,
  "tables": { "orders": { "rows": 19512, "crc": 3141592653 }, "order_items": { "rows": 80211, "crc": 27182818 } } }
```

(The events endpoint already accepts `finished.data` objects; the server reads `verify` from it.)

Server:

- Stores a `backup_verifications` row: instance, command id, epoch, snapshot_file, shop result (JSON),
  status `waiting_shadow` → `match` | `mismatch` | `error`, differing tables (JSON list of
  `{table, shop_rows, shadow_rows, shop_crc, shadow_crc}`), checked_at.
- The comparison runs inside the shadow Apply job (8.7), holding the per-instance lock: when every
  piece whose `binlog_file` sorts before `snapshot_file` (same epoch) is applied and the piece starting
  at `snapshot_file` is not, it computes the same query on the shadow database (same column rules,
  shadow table set = shop table set; a table missing on one side is a difference) and compares. Then it
  continues applying.
- If the snapshot's pieces are older than the shadow's base copy, or the epoch changed, or the shadow is
  `error` → status `error` with the reason. A verification still `waiting_shadow` after 24 h → `error`.
- The backup card shows the last check (time, result, differing tables) and a 14-day history.

### 9.2 Local API for the POS (god mode)

The agent listens on `127.0.0.1:47200` (HTTP, loopback only; flag `--local-addr`). Every request needs
`Authorization: Bearer <local key>`. At start the agent creates `/etc/turbo-agent/local.key` (32
random bytes, hex) if missing, owner `root`, group `nobody`, mode `0640`, so PHP-FPM (`nobody`) can
read it. Responses are JSON.

| method + path | what it does |
| --- | --- |
| `GET /local/v1/status` | `{ "agent_version", "connected": true/false (last server contact < 90 s), "server_url", "backup": <the heartbeat backup object>, "last_verify": { "at", "status" } | null }` |
| `POST /local/v1/backup/enable` `{"interval_minutes": 30}` | forwards to the server (9.3) |
| `POST /local/v1/backup/disable` `{}` | forwards to the server |
| `POST /local/v1/backup/now` `{}` | forwards to the server |
| `POST /local/v1/backup/verify` `{}` | forwards to the server |

Every POST body may carry `"by": "<POS user name>"` (shown in manage_operations as «من نظام نقاط البيع:
<name>»). The agent never changes its own backup settings from a local call: the server stays the only
place that creates epochs and signed commands, so both sides stay in agreement. Forwarding returns
`202 {"command_id": "…"}`; the command arrives through normal polling within seconds. Server
unreachable → `503 {"error":"server_unreachable"}`. Server refusal → the same status code and body.
Wrong or missing key → `401`.

`last_verify` comes from the agent's own memory of its last `backup.verify` (it does not know the
comparison result; the server reports it in 9.3's response and the agent keeps the latest value from
there).

### 9.3 Requests from the shop (server)

`POST /api/agent/v1/backup/requests` (agent auth) `{"action": "enable"|"disable"|"now"|"verify",
"interval_minutes": 30, "by": "…"}`. The server runs the same `BackupManager` method the web button
uses (`enable` uses the instance's existing `full_every_days`/`full_hour`) and records `by` in the
command's `issued_by_label`. `201 {"command_id": "…"}`. `409 {"error":"busy"}` when an identical
command is still queued or delivered. `422` for a bad action or interval.

`GET /backup/head` (7.6) also returns `"last_verify": {"at", "status", "mismatched_tables"} | null`
so the POS page can show the last nightly result.

### 9.4 Email alerts (server)

`php artisan backup:alerts` runs every 5 minutes. Recipients: `BACKUP_ALERT_EMAILS` (comma separated);
when empty, alerts are only shown on the page. Mail goes through the normal Laravel mailer
(`MAIL_*`). Conditions, per instance with backup enabled:

| key | when | recovered when |
| --- | --- | --- |
| `behind` | no confirmed piece for more than the red threshold of `BackupHealth` (2 × interval + 30 min, at least 2 h) while the agent is online | a piece is confirmed |
| `silent` | no heartbeat for more than `BACKUP_ALERT_SILENT_HOURS` (default 12; shops close at night) | a heartbeat arrives |
| `chain` | agent state `chain_mismatch` or `error` for more than 30 min | state `active` |
| `full_copy` | no complete `db` copy for more than `full_every_days + 1` days | a copy completes |
| `verify` | the latest verification is `mismatch` (sent at once) or `error` | a later verification is `match` |
| `shadow` | shadow state `error` for more than 30 min | shadow `in_sync` or `behind` |

One email when a condition starts, one «تمت المعالجة» email when it recovers, never repeats in between
(state in a `backup_alerts` table: instance, key, started_at, notified_at, resolved_at). Subject and body
in Modern Standard Arabic with the shop name, the problem, since when, and a link to the shop page. The
page lists open alerts at the top of the backup card and the instances list shows a red badge.
