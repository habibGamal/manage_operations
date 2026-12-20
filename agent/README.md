# turbo-agent

Go agent that runs on each shop VM (Alpine 3.22, OpenRC) and talks to
manage_operations over outbound HTTPS only. The binding contract is
[`../docs/agent-protocol.md`](../docs/agent-protocol.md).

## Build

```sh
cd agent
make test                  # go vet + go test
make dist                  # dist/turbo-agent-0.4.0-linux-amd64 + .sha256 (older versions stay in dist/)
```

`make dist` builds a static binary (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64`, version injected with
`-ldflags -X main.version=...`). No third-party Go modules are used.

## Install on a VM

```sh
install -m 0755 turbo-agent-0.4.0-linux-amd64 /usr/local/bin/turbo-agent
install -m 0755 openrc/turbo-agent /etc/init.d/turbo-agent
rc-update add turbo-agent default
rc-service turbo-agent start
```

Needed on the VM: `git`, `php`, `curl`, `su` (busybox), and `mariadb-client` (`mariadb-admin ping`, the `mariadb` client and `mariadb-dump` for backup), plus `tar` and `gzip` (busybox is enough).
On first start the agent reads `MANAGE_OPERATIONS_URL`, `APP_ID`, `MANAGEMENT_SECRET_KEY` from
`/var/www/turbo_restaurant/larament/.env` and enrolls by itself; `turbo-agent enroll` does it once by hand.

Subcommands: `run` (service), `enroll`, `status` (config without the key, last heartbeat/command, unsent
outbox files), `version`.

## Paths and overrides

| What | Default | Flag | Env |
| --- | --- | --- | --- |
| Config (0600) | `/etc/turbo-agent/config.json` | `--config` | `TURBO_AGENT_CONFIG` |
| State (seen.json, outbox/, status.json, backup-ledger.json, backup-tmp/, tmp/, restore-safety/) | `/var/lib/turbo-agent` | `--state-dir` | `TURBO_AGENT_STATE_DIR` |
| POS repo | `/var/www/turbo_restaurant` | `--pos-dir` | `TURBO_AGENT_POS_DIR` |
| Log (10 MB, 3 rotated files) | `/var/log/turbo-agent.log` | `--log` | `TURBO_AGENT_LOG` |
| Binary watched for self-restart | `/usr/local/bin/turbo-agent` | `--binary` | `TURBO_AGENT_BIN` |
| MariaDB include dir (`turbo-backup.cnf`) | `/etc/my.cnf.d` | `--mycnf-dir` | `TURBO_AGENT_MYCNF_DIR` |
| `mariadb` client binary | `mariadb` (PATH) | `--mariadb-bin` | `TURBO_AGENT_MARIADB` |
| Binlog directory (reading pieces, `log_bin` in the cnf) | from `@@log_bin_basename` (cnf: `/var/lib/mysql`) | `--binlog-dir` | `TURBO_AGENT_BINLOG_DIR` |
| `mariadb-dump` binary (full copies, restore safety dump) | `mariadb-dump` (PATH) | `--mariadb-dump-bin` | `TURBO_AGENT_MARIADB_DUMP` |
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

## Full copies and restore (protocol 8, v1.2, agent 0.3.0)

Implemented in `backup_full.go` (copies, upload, schedule) and `backup_restore.go` (`backup.restore`).

- **Settings**: `backup.enable` also takes `full_every_days` (default 7, 1..365) and `full_hour` (default 3, 0..23, VM local time); `GET /backup/head`
  carries the same two fields and the agent follows the server. Stored in the ledger.
- **When**: right after an epoch is `active` (the first full of the epoch), when the newest completed `db` copy of the epoch is older than
  `full_every_days` at the first tick at or after `full_hour`, and on `backup.full_now {"kinds": ["db","files"]}` (default both). Always `db`, then `files`.
  One full job runs at a time, in its own goroutine; piece cycles continue. MariaDB statements of cycles and dumps are serialised by a mutex.
- **db copy**: `mariadb-dump --single-transaction --flush-logs --master-data=2 --gtid --routines --triggers --events --hex-blob --default-character-set=utf8mb4 <db>`
  piped through gzip into `<state>/tmp/full-<id>.sql.gz` (no `--databases`). `CHANGE MASTER TO MASTER_LOG_FILE/POS` is read from the first 60 lines;
  the `SET GLOBAL gtid_slave_pos` line is taken wherever it is (a real mariadb-dump prints it near the end of the file). Either missing = error, retried later.
- **files copy**: `tar -czf ... -C <larament> storage/app storage/logs/shifts` (missing folders skipped; none = nothing to copy). A file that grows
  while it is read (open shift log) is not an error.
- **Upload**: `POST /backup/fulls`, `PUT .../chunks/{n}` (8 MiB, `X-Chunk-Sha256`), `POST .../complete`. Progress is in the ledger (`fulls_in_progress`);
  after a restart or network error the agent asks `GET /backup/fulls/{id}` and sends only the missing chunks (a lost temp file means a new copy).
  `wrong_epoch`, `bad_chunk_size`, `chunk_conflict` and `sha_mismatch` on complete drop the copy; the scheduler makes a new one after a back-off.
  Confirmed copies go to the ledger `fulls` list (last 10); temp files are deleted after confirmation.
- **Heartbeat**: `backup.db_name`, `last_full`, `next_full_at`, `full_upload` (kind, id, chunk, chunks, percent, kbps); the busy interval (5 s) applies while it uploads.
- **backup.restore** `{restore_id, size, sha256}`: steps `backup`, `maintenance_on`, `download` (`Range` resume, size + SHA-256 check, bearer auth),
  `safety_dump` (`restore-safety/<time>.sql.gz`, last 3 kept), `import` (drops all tables, views, routines and events of the database, then imports
  with `SET SESSION sql_log_bin=0`), `maintenance_off` (always), `health`. A failed import is rolled back from the safety dump (step `rollback`) and reported `failed`.
  On success the agent starts a new epoch (= command id) and holds all uploads (ledger `hold_epoch`) until the server stored the command's `finished`
  event; then the first piece and the first full copy follow.
- **Dump and views**: the dump has no `CREATE DATABASE`/`USE` and imports into any database name. Checked on MariaDB 10.11: views are written without the
  schema name. Triggers, procedures and views keep the text as it was created, so objects created with `turbo_db.` inside their body would still point at `turbo_db`.

### Tests

`go test ./...` also covers: dump header parsing, chunk math, scheduling, ledger resume, and integration tests with a fake server for full uploads
(chunks, resume after a dropped connection and after an agent restart, `sha_mismatch`, protocol errors), `backup.full_now` and `backup.restore`
(happy path with `Range` resume, new epoch and upload hold, rollback after a failed import, wrong sha). The real-MariaDB test
`TestE2ERealMariaDBFullCopyAndRestore` (same opt-in flag) dumps a database with a view, trigger, procedure and blob, imports it into another database name,
restores it into the shop database and rolls back a broken restore file.

## Nightly check and local API (protocol 9, v1.3, agent 0.4.0)

### `backup.verify` (9.1)

Implemented in `backup_verify.go`. One `mariadb` client session runs the whole script (`BuildVerifyScript`): `FLUSH TABLES WITH READ LOCK`,
`START TRANSACTION WITH CONSISTENT SNAPSHOT`, `FLUSH BINARY LOGS`, `SHOW MASTER STATUS` (file = `snapshot_file`), `UNLOCK TABLES`, one fingerprint
`SELECT` per base table, the table/column listing again, `COMMIT`. The command holds the backup lock and the MariaDB mutex (no cycle, dump or
other statement runs meanwhile), then makes the scheduler run a piece cycle at once (the file closed by the FLUSH becomes a piece) and finishes with
`finished.data.verify` = `{snapshot_file, taken_at, duration_ms, tables: {name: {rows, crc}}}`. The table list is read first (separate call); the
listing inside the transaction must be identical, otherwise the command fails with "table structure changed" (run it again). It also fails when
backup is disabled, stopped or on hold, or the binary log is off.

**The exact expression (the server must use the same, per table, in the shadow database):**

```sql
-- session: SET NAMES utf8mb4; SET SESSION time_zone = '+00:00';
SELECT COUNT(*), COALESCE(BIT_XOR(CRC32(CONCAT_WS('#', <term of every column>))), 0) FROM `db`.`table`
```

- Columns: every column of the base table in `information_schema.COLUMNS.ORDINAL_POSITION` order. Base tables only (views skipped), sorted by name.
- Term of a column whose `DATA_TYPE` is `binary`, `varbinary`, `tinyblob`, `blob`, `mediumblob`, `longblob` (also `bit` and the spatial types):
  ``IFNULL(HEX(`col`), _utf8mb4 0x5C4E)``.
- Term of every other column: ``IFNULL(CAST(`col` AS CHAR CHARACTER SET utf8mb4), _utf8mb4 0x5C4E)``.
- `_utf8mb4 0x5C4E` is the two characters `\N` (the NULL marker). It is a hex literal on purpose: the string literal `'\N'` means just `N` unless
  `NO_BACKSLASH_ESCAPES` is set, so the shop and the shadow could disagree.
- `time_zone = '+00:00'` in the session: TIMESTAMP columns print in the session zone.
- Identifiers are quoted with backticks (a backtick in a name is doubled). Names containing a backslash or a tab are refused.

Go helpers (also used by the tests, copy their output): `BuildVerifyColumnExpr`, `BuildVerifyTableQuery(db, table)`, `BuildVerifySchemaQuery(db)`,
`ParseVerifySchema`, `BuildVerifyScript`, `ParseVerifyOutput`. Limit: a MyISAM table is read live, not from the snapshot.

### Local API for the POS (9.2)

`GET /local/v1/status`, `POST /local/v1/backup/{enable,disable,now,verify}` on `127.0.0.1:47200` (`--local-addr`, env `TURBO_AGENT_LOCAL_ADDR`; only
loopback addresses are accepted, the agent refuses to start with another one; empty = off). `Authorization: Bearer <key>`; the key is
`/etc/turbo-agent/local.key` (`--local-key`, env `TURBO_AGENT_LOCAL_KEY`), created at start when missing: 64 hex characters (32 random bytes), owner
`root`, group `nobody`, mode `0640` (without group `nobody` it is `0600` and a warning is logged). A wrong or missing key is `401` (constant-time compare).

```sh
KEY=$(cat /etc/turbo-agent/local.key)
curl -s -H "Authorization: Bearer $KEY" http://127.0.0.1:47200/local/v1/status
curl -s -H "Authorization: Bearer $KEY" -d '{"interval_minutes":30,"by":"Ahmed"}' http://127.0.0.1:47200/local/v1/backup/enable
```

POSTs take `{"interval_minutes": 30, "by": "<POS user>"}` (`interval_minutes` only for `enable`, default 30; `by` is cut to 100 characters) and are
forwarded to `POST /api/agent/v1/backup/requests` (9.3). Answers: `201` of the server becomes `202 {"command_id": "..."}`; any other server answer keeps its
status and JSON body (`409 busy`, `422`); a body that is not JSON becomes `{"error":"server_error","status":N}`; the server unreachable is
`503 {"error":"server_unreachable"}`. The agent never changes its backup settings itself, the command arrives by normal polling.
`status` returns `{agent_version, connected, server_url, backup, last_verify}`: `connected` = the server answered within 90 s, `backup` = the
heartbeat object, `last_verify` = `{at, status[, mismatched_tables]}` or `null`: taken from `GET /backup/head` whenever the agent reads it, and set
to `{at: taken_at, status: "waiting_shadow"}` by an own `backup.verify` until the server reports a result for that or a newer snapshot.

### Tests (0.4.0)

Unit tests: expression builder (binary, NULL, quoting), script order, output parsing, schema-change detection, key file creation and permissions,
loopback check, Bearer auth. Integration tests with the fake server and a fake `mariadb`: payload, piece after verify, failures, forwarding,
relayed errors, 503, `connected`, `last_verify`. `TestE2ERealMariaDBVerify` (opt-in, see above) runs `backup.verify` on a database with BLOB/BINARY/BIT,
NULLs, emoji and Arabic text, imports a dump into another database and runs the same expression there (also with `NO_BACKSLASH_ESCAPES`): identical results.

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
- Full copy fails with "mariadb-dump ...": check `mariadb-dump` is installed (`mariadb-client`) and root can use the socket; the error shows in `backup.last_error`.
- Restore failed at `import`: the previous database is put back from `<state>/restore-safety/`; the newest files stay there for manual use.
- Backup `error` "pieces missing, a new epoch is needed": the server needs pieces whose binlog files are gone; start a new epoch.
- Local API: `curl` gets `401`: wrong key or the POS user cannot read `/etc/turbo-agent/local.key` (needs group `nobody`, mode 0640). `503 server_unreachable`: no route to manage_operations.
- `backup.verify` fails with "table structure changed": a migration ran during the check; queue it again.
- Command seen as "already executed": ids in `/var/lib/turbo-agent/seen.json`; do not edit it to re-run a command, queue a new one.
