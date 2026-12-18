# turbo-agent

Go agent that runs on each shop VM (Alpine 3.22, OpenRC) and talks to
manage_operations over outbound HTTPS only. The binding contract is
[`../docs/agent-protocol.md`](../docs/agent-protocol.md).

## Build

```sh
cd agent
make test                  # go vet + go test
make dist                  # dist/turbo-agent-0.2.0-linux-amd64 + .sha256 (older versions stay in dist/)
```

`make dist` builds a static binary (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64`, version injected with
`-ldflags -X main.version=...`). No third-party Go modules are used.

## Install on a VM

```sh
install -m 0755 turbo-agent-0.2.0-linux-amd64 /usr/local/bin/turbo-agent
install -m 0755 openrc/turbo-agent /etc/init.d/turbo-agent
rc-update add turbo-agent default
rc-service turbo-agent start
```

Needed on the VM: `git`, `php`, `curl`, `su` (busybox), and `mariadb-client` (`mariadb-admin ping`, and the `mariadb` client for backup).
On first start the agent reads `MANAGE_OPERATIONS_URL`, `APP_ID`, `MANAGEMENT_SECRET_KEY` from
`/var/www/turbo_restaurant/larament/.env` and enrolls by itself; `turbo-agent enroll` does it once by hand.

Subcommands: `run` (service), `enroll`, `status` (config without the key, last heartbeat/command, unsent
outbox files), `version`.

## Paths and overrides

| What | Default | Flag | Env |
| --- | --- | --- | --- |
| Config (0600) | `/etc/turbo-agent/config.json` | `--config` | `TURBO_AGENT_CONFIG` |
| State (seen.json, outbox/, status.json, backup-ledger.json, backup-tmp/) | `/var/lib/turbo-agent` | `--state-dir` | `TURBO_AGENT_STATE_DIR` |
| POS repo | `/var/www/turbo_restaurant` | `--pos-dir` | `TURBO_AGENT_POS_DIR` |
| Log (10 MB, 3 rotated files) | `/var/log/turbo-agent.log` | `--log` | `TURBO_AGENT_LOG` |
| Binary watched for self-restart | `/usr/local/bin/turbo-agent` | `--binary` | `TURBO_AGENT_BIN` |
| MariaDB include dir (`turbo-backup.cnf`) | `/etc/my.cnf.d` | `--mycnf-dir` | `TURBO_AGENT_MYCNF_DIR` |
| `mariadb` client binary | `mariadb` (PATH) | `--mariadb-bin` | `TURBO_AGENT_MARIADB` |
| Binlog directory (reading pieces, `log_bin` in the cnf) | from `@@log_bin_basename` (cnf: `/var/lib/mysql`) | `--binlog-dir` | `TURBO_AGENT_BINLOG_DIR` |
| MariaDB restart command (run with `/bin/sh -c`) | `rc-service mariadb restart` | `--db-restart-cmd` | `TURBO_AGENT_DB_RESTART` |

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

## Backup (protocol 7, v1.1)

Continuous backup of the POS database (`DB_DATABASE` from the POS `.env`, `turbo_db` when absent) by shipping closed
MariaDB binary log files ("pieces") to manage_operations. Implemented in `backup*.go`.

- **Commands**: `backup.enable {interval_minutes}` (default 30, clamped 5..240, unknown args ignored, `[]` accepted as empty args;
  starts a new epoch = the command id), `backup.disable`, `backup.now`, `backup.apply_config` (steps `db_config`, `db_restart`, `db_verify`).
- **MariaDB settings** (`<mycnf-dir>/turbo-backup.cnf`, written atomically): `server_id`, `log_bin = <binlog dir>/binlog`, `binlog_format = ROW`,
  `sync_binlog = 1`, `binlog_do_db`, `max_binlog_size = 64M`, `binlog_expire_logs_seconds = 1209600`. Applied by restarting MariaDB and
  verifying `SELECT @@log_bin, @@binlog_format, @@sync_binlog` = `1, ROW, 1`; the restart happens in `backup.apply_config` or in the deploy's `db_config` step.
- **State** (heartbeat `backup.state`): `off`, `needs_restart`, `active`, `error` (retried with backoff), `chain_mismatch` (uploads stop, persisted,
  only a new `backup.enable` epoch lifts it).
- **Ledger** `/var/lib/turbo-agent/backup-ledger.json` (0600, atomic writes) holds enabled, interval, epoch, `epoch_first_file`, the receipt chain,
  last confirmed seq/time and one record per piece (file, GTID range, sha256, chain, confirmed). It is not in `config.json`, so a re-enrollment keeps it.
- **Cycle** (every `interval_minutes`, on `backup.now`, and as the deploy's `backup` step): head check (7.6, the server's enabled/interval/epoch wish wins)
  -> `FLUSH BINARY LOGS` -> `SHOW BINARY LOGS` -> `Gtid_list` of each closed file and its successor (`SHOW BINLOG EVENTS IN '<file>' LIMIT 5`) ->
  gzip (deterministic) to `backup-tmp/` -> `PUT /backup/pieces/{seq}` -> compare the receipt with `hex(sha256(prevChain + sha))`.
  Retries after network errors do not flush again; pieces are made even while the server is unreachable and wait in the ledger. Every 409 triggers
  a head check: a server that is behind gets the missing pieces resent (when the files still exist, else state `error`: "pieces missing, a new epoch is needed").
- **Scheduler** runs in its own goroutine, never blocks command polling, and shares one mutex with backup commands, the MariaDB reconfiguration and the
  deploy's `backup` step (the deploy waits at most 120 s for it; a failed `backup` step never fails the deploy, it is added to `finished.message`).
  While a piece uploads the heartbeat uses the busy interval (5 s) and `backup.current_upload` carries `seq`, `percent` and `kbps` (kilobits/s).
- **Clean-up**: after a cycle `PURGE BINARY LOGS TO '<next file>'` removes the longest prefix of files that are confirmed and older than 7 days
  (a pre-epoch file is never confirmed, so it stays until `binlog_expire_logs_seconds` removes it). Closed files of the epoch that stayed unconfirmed
  for more than 10 days put a warning into `last_error`.

### Tests

`go test ./...` is hermetic: unit tests (GTID parsing, chain vector also checked against PHP, ledger, purge selection, my.cnf, epochs, interval clamp) and
integration tests with a fake server (`/backup/head`, `PUT /backup/pieces/{seq}` with the 7.5 rules) and a fake `mariadb`/`rc-service` (shell shims over a
directory of fake binlog files). The real-MariaDB test is opt-in (root, `mariadb-server` and `mariadb-client` installed, starts a private mariadbd):

```sh
TURBO_E2E_MARIADB=1 go test -count=1 -run TestE2ERealMariaDB -v ./...
```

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
- Backup `needs_restart`: run `backup.apply_config` (restarts MariaDB) or deploy; `db_verify` fails when another file in `/etc/my.cnf.d` overrides the settings.
- Backup `chain_mismatch`: the server's receipt differed from the agent's chain; start a new epoch with `backup.enable`.
- Backup `error` "pieces missing, a new epoch is needed": the server needs pieces whose binlog files are gone; start a new epoch.
- Command seen as "already executed": ids in `/var/lib/turbo-agent/seen.json`; do not edit it to re-run a command, queue a new one.
