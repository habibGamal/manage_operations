package main

// Real MariaDB end-to-end test of the backup piece maker. It is skipped unless
//
//	TURBO_E2E_MARIADB=1 go test -run TestE2ERealMariaDB -v ./...
//
// is used, so `go test ./...` stays hermetic. It needs root plus mariadbd,
// mariadb, mariadb-admin, mariadb-install-db and mariadb-binlog on PATH (apt:
// mariadb-server mariadb-client). It starts a private mariadbd (own datadir
// and socket, skip-networking) and lets the agent configure it through the
// real backup.enable / backup.apply_config path, then makes pieces with
// FLUSH / SHOW BINARY LOGS / SHOW BINLOG EVENTS against real output, and
// checks that the uploaded files are valid binlogs holding the inserted rows.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestE2ERealMariaDB(t *testing.T) {
	if os.Getenv("TURBO_E2E_MARIADB") != "1" {
		t.Skip("set TURBO_E2E_MARIADB=1 to run against a real MariaDB")
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root (mariadbd --user=root)")
	}
	for _, b := range []string{"mariadbd", "mariadb", "mariadb-admin", "mariadb-install-db", "mariadb-binlog"} {
		if _, err := exec.LookPath(b); err != nil {
			t.Skipf("%s not installed", b)
		}
	}
	look := func(n string) string { p, _ := exec.LookPath(n); return p }

	root := t.TempDir()
	datadir, cnfDir, sock := filepath.Join(root, "data"), filepath.Join(root, "my.cnf.d"), filepath.Join(root, "sock")
	defaults := filepath.Join(root, "my.cnf")
	os.MkdirAll(cnfDir, 0o755)
	os.WriteFile(defaults, []byte(fmt.Sprintf("[mysqld]\ndatadir=%s\nsocket=%s\nskip-networking\nuser=root\npid-file=%s/pid\n[client]\nsocket=%s\n!includedir %s\n",
		datadir, sock, root, sock, cnfDir)), 0o644)
	if out, err := exec.Command("mariadb-install-db", "--no-defaults", "--datadir="+datadir, "--user=root", "--auth-root-authentication-method=socket").CombinedOutput(); err != nil {
		t.Fatalf("mariadb-install-db: %v\n%s", err, out)
	}

	bin := filepath.Join(root, "bin")
	os.MkdirAll(bin, 0o755)
	wrapper := filepath.Join(bin, "mariadb")
	os.WriteFile(wrapper, []byte(fmt.Sprintf("#!/bin/sh\nexec %s --defaults-file=%s \"$@\"\n", look("mariadb"), defaults)), 0o755)
	restart := filepath.Join(bin, "restart-db")
	os.WriteFile(restart, []byte(fmt.Sprintf(`#!/bin/sh
if [ -S %[2]s ]; then %[4]s --defaults-file=%[1]s shutdown; fi
for i in $(seq 1 100); do [ -S %[2]s ] || break; sleep 0.2; done
setsid %[3]s --defaults-file=%[1]s >> %[5]s/mariadbd.log 2>&1 < /dev/null &
for i in $(seq 1 150); do %[6]s --defaults-file=%[1]s -e 'select 1' >/dev/null 2>&1 && exit 0; sleep 0.2; done
echo "mariadbd did not come up" >&2; exit 1
`, defaults, sock, look("mariadbd"), look("mariadb-admin"), root, look("mariadb"))), 0o755)
	t.Cleanup(func() {
		exec.Command(look("mariadb-admin"), "--defaults-file="+defaults, "shutdown").Run()
		time.Sleep(time.Second)
	})
	if out, err := exec.Command("/bin/sh", restart).CombinedOutput(); err != nil {
		t.Fatalf("start mariadbd: %v\n%s", err, out)
	}
	sql := func(q string) string {
		t.Helper()
		out, err := exec.Command(wrapper, "-N", "-B", "-e", q).CombinedOutput()
		if err != nil {
			t.Fatalf("mariadb %q: %v\n%s", q, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	version := sql("SELECT VERSION()")
	t.Logf("real MariaDB version: %s", version)
	sql("CREATE DATABASE turbo_db")
	sql("CREATE TABLE turbo_db.orders (id INT PRIMARY KEY AUTO_INCREMENT, note VARCHAR(100)) ENGINE=InnoDB")
	sql("INSERT INTO turbo_db.orders (note) VALUES ('before-the-epoch')")
	if got := sql("SELECT @@log_bin"); got != "0" {
		t.Fatalf("binary log should be off at the start, got %s", got)
	}

	ops := newFakeOps(t)
	pos := newFakePos(t, okScript)
	e := &bkEnv{t: t, ops: ops, pos: pos}
	e.a, _, _ = startAgentWith(t, ops, pos, func(a *Agent) {
		a.P.MariaDB = wrapper
		a.P.MyCnfDir = cnfDir
		a.P.BinlogDir = datadir
		a.P.DBRestart = restart
		a.BackupTick = 50 * time.Millisecond
		a.BackupNowTimeout = 30 * time.Second
		a.DBVerifyTimeout = 60 * time.Second
	})

	ops.bk.setWish(true, "ep-real", 30)
	e.mustSucceed("ep-real", "backup.enable", `{"interval_minutes": 30}`)
	e.waitBackup("needs_restart", func(b map[string]any) bool { return b["state"] == "needs_restart" })
	f := e.mustSucceed("apply-real", "backup.apply_config", "")
	t.Logf("apply_config: %v", f.Data["message"])
	if got := sql("SELECT @@log_bin, @@binlog_format, @@sync_binlog"); got != "1\tROW\t1" {
		t.Fatalf("settings in effect: %q", got)
	}
	if got := sql("SHOW MASTER STATUS"); !strings.Contains(got, "turbo_db") {
		t.Fatalf("binlog_do_db not in effect: %q", got)
	}
	e.waitBackup("active", func(b map[string]any) bool { return b["state"] == "active" })
	first := e.ledger().EpochFirstFile
	if first == "" || first == "binlog.000001" {
		t.Fatalf("epoch_first_file = %q (the restart's own file must come before it)", first)
	}

	var inserted []string
	cycle := func(n int, label string) {
		for i := 0; i < n; i++ {
			note := fmt.Sprintf("%s-row-%d", label, i)
			sql(fmt.Sprintf("INSERT INTO turbo_db.orders (note) VALUES ('%s')", note))
			inserted = append(inserted, note)
		}
		e.mustSucceed("now-"+label, "backup.now", "")
	}
	cycle(3, "alpha")
	cycle(2, "beta")
	cycle(0, "empty") // a cycle with no writes still produces a (tiny) valid piece
	cycle(4, "gamma")
	ps := e.waitStored(4)
	checkPieces(t, ps)
	t.Logf("pieces: %d, gtids %s -> %s", len(ps), ps[0].from, ps[len(ps)-1].to)

	// every uploaded piece is a valid binlog; together they hold exactly the post-epoch rows
	all := ""
	for _, p := range ps {
		raw := gunzip(t, p.body)
		file := filepath.Join(root, fmt.Sprintf("piece-%d.binlog", p.seq))
		os.WriteFile(file, raw, 0o644)
		if string(raw) != string(mustRead(t, filepath.Join(datadir, p.file))) {
			t.Fatalf("piece %d is not byte-identical to %s", p.seq, p.file)
		}
		out, err := exec.Command("mariadb-binlog", "-v", "--base64-output=DECODE-ROWS", file).CombinedOutput()
		if err != nil {
			t.Fatalf("mariadb-binlog piece %d: %v\n%s", p.seq, err, out)
		}
		all += string(out)
	}
	for _, note := range inserted {
		if !strings.Contains(all, "'"+note+"'") {
			t.Errorf("row %q not found in the decoded pieces", note)
		}
	}
	if strings.Contains(all, "before-the-epoch") {
		t.Error("rows written before the epoch must not be in the pieces")
	}
	if !strings.Contains(all, "INSERT INTO `turbo_db`.`orders`") {
		t.Errorf("no row events decoded:\n%.2000s", all)
	}

	// 7.4: the gtid_from of piece 1 is the Gtid_list at the start of epoch_first_file, as MariaDB itself reports it
	ev := sql(fmt.Sprintf("SHOW BINLOG EVENTS IN '%s' LIMIT 5", first))
	if !strings.Contains(ev, ps[0].from) {
		t.Errorf("gtid_from %s not in real events:\n%s", ps[0].from, ev)
	}

	// 7.7 on the real server: old and confirmed files go, the unconfirmed pre-epoch file blocks first
	old := time.Now().Add(-9 * 24 * time.Hour)
	entries, _ := filepath.Glob(filepath.Join(datadir, "binlog.0*"))
	for _, f := range entries {
		os.Chtimes(f, old, old)
	}
	e.mustSucceed("now-purge-1", "backup.now", "")
	if !strings.Contains(sql("SHOW BINARY LOGS"), "binlog.000001") {
		t.Fatal("the unconfirmed pre-epoch file must block PURGE")
	}
	sql("PURGE BINARY LOGS TO '" + first + "'") // stands in for binlog_expire_logs_seconds
	for _, f := range entries {
		os.Chtimes(f, old, old)
	}
	e.mustSucceed("now-purge-2", "backup.now", "")
	logs := sql("SHOW BINARY LOGS")
	if strings.Contains(logs, first) {
		t.Fatalf("confirmed files older than 7 days should be purged:\n%s", logs)
	}
	t.Logf("binary logs after purge:\n%s", logs)
	hb := e.waitBackup("healthy", func(b map[string]any) bool { return b["state"] == "active" && b["waiting_pieces"].(float64) == 0 })
	t.Logf("heartbeat backup object: %v", hb)
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
