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
