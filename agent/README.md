# turbo-agent

Go agent that runs on each shop VM (Alpine 3.22, OpenRC) and talks to
manage_operations over outbound HTTPS only. The binding contract is
[`../docs/agent-protocol.md`](../docs/agent-protocol.md).

## Build

```sh
cd agent
make test                  # go vet + go test
make dist VERSION=0.1.0    # dist/turbo-agent-0.1.0-linux-amd64 + .sha256
```

`make dist` builds a static binary (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64`, version injected with
`-ldflags -X main.version=...`). No third-party Go modules are used.

## Install on a VM

```sh
install -m 0755 turbo-agent-0.1.0-linux-amd64 /usr/local/bin/turbo-agent
install -m 0755 openrc/turbo-agent /etc/init.d/turbo-agent
rc-update add turbo-agent default
rc-service turbo-agent start
```

Needed on the VM: `git`, `php`, `curl`, `su` (busybox), and `mariadb-client` (for `mariadb-admin ping`).
On first start the agent reads `MANAGE_OPERATIONS_URL`, `APP_ID`, `MANAGEMENT_SECRET_KEY` from
`/var/www/turbo_restaurant/larament/.env` and enrolls by itself; `turbo-agent enroll` does it once by hand.

Subcommands: `run` (service), `enroll`, `status` (config without the key, last heartbeat/command, unsent
outbox files), `version`.

## Paths and overrides

| What | Default | Flag | Env |
| --- | --- | --- | --- |
| Config (0600) | `/etc/turbo-agent/config.json` | `--config` | `TURBO_AGENT_CONFIG` |
| State (seen.json, outbox/, status.json) | `/var/lib/turbo-agent` | `--state-dir` | `TURBO_AGENT_STATE_DIR` |
| POS repo | `/var/www/turbo_restaurant` | `--pos-dir` | `TURBO_AGENT_POS_DIR` |
| Log (10 MB, 3 rotated files) | `/var/log/turbo-agent.log` | `--log` | `TURBO_AGENT_LOG` |
| Binary watched for self-restart | `/usr/local/bin/turbo-agent` | `--binary` | `TURBO_AGENT_BIN` |

`TURBO_AGENT_STDERR=0` stops the stderr copy of the log (the OpenRC script sets it). Flags beat env, env beats defaults.
Run locally without root: `turbo-agent run --config /tmp/c.json --state-dir /tmp/s --pos-dir /tmp/pos --log /tmp/a.log`.

## How it works

- **Enroll**: HMAC-SHA256 (hex) over `app_id\ntimestamp\nnonce` with `MANAGEMENT_SECRET_KEY`; result saved to config.
  Any `401` later triggers a re-enroll and one retry.
- **Heartbeat** goroutine: every `heartbeat_seconds` (60) idle, `busy_heartbeat_seconds` (5) while a command runs;
  state changes send one immediately. `mariadb` comes from `mariadb-admin ping` (then `mysqladmin`); a missing tool reads as `down`.
- **Poll** `GET /commands/next` every `poll_seconds` while idle, one command at a time.
- **Validation** (in order): Ed25519 signature, `app_id`, `expires_at`, replay (last 500 ids in `seen.json`), known type.
  Failures are reported as `finished: rejected` and never run.
- **Events** go to `outbox/<id>.jsonl` first, are sent about every second (immediately for `accepted`/`finished`),
  and the file is deleted when the server's `last_seq` covers `finished`. Seq numbers are fixed, so resends are idempotent.
  After a restart, leftover files are sent before polling; a command that was running when the agent died is closed with `failed`.
- **Network errors** never stop a loop: exponential backoff with jitter, capped at 60 s.
- **deploy**: see contract section 5. `php artisan down/up` run via `su -s /bin/sh nobody -c 'cd larament && exec php artisan ...'`.
  `deploy.sh` is copied to a temp file and run with `/bin/sh` and `TURBO_AGENT=1`; `::step:: key label` lines become step events.
  A 30 minute timeout kills the whole process group; `maintenance_off` and `health` always run.
- **Self-restart**: after a command and its events are flushed, if the binary's size or mtime changed since start the agent exits 0 and
  supervise-daemon restarts it.

## Troubleshooting

- `rc-service turbo-agent status`, `tail -f /var/log/turbo-agent.log`, `turbo-agent status`.
- Log says "not enrolled ... staying idle": `MANAGE_OPERATIONS_URL`, `APP_ID` or `MANAGEMENT_SECRET_KEY` is missing in the POS `.env`
  (the warning repeats every 10 minutes; the file is re-read every 30 s).
- `enrollment refused: HTTP 401 invalid_signature`: wrong `MANAGEMENT_SECRET_KEY`, or the VM clock is off by more than 300 s.
  `404 unknown_instance`: run `app:register-with-management` on the POS.
- Heartbeat shows `mariadb: down` although it runs: `mariadb-admin ping` must work as root over the socket.
- Deploy fails at `pull` with "dubious ownership": the agent already sets `safe.directory=*` for its git calls; check manually with `git -C /var/www/turbo_restaurant status`.
  Files pulled as root may need `chown` to `nobody` inside `deploy.sh`.
- Health check fails: the check treats a connection failure (`000`) and any 5xx as failure, with 3 attempts 3 s apart.
- Unsent events (`turbo-agent status` shows outbox files): the server was unreachable; they are sent automatically when it returns.
- Command seen as "already executed": ids in `/var/lib/turbo-agent/seen.json`; do not edit it to re-run a command, queue a new one.
