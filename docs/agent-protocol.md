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
the VM are ignored. Full copies, restore and the shadow database come in the next step and are not part
of v1.1.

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
