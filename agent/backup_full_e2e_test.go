package main

// Real MariaDB end-to-end test of full copies and backup.restore (protocol
// section 8). Skipped unless TURBO_E2E_MARIADB=1 (see backup_e2e_test.go).
// It starts its own private mariadbd; no other database is touched.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type realDB struct {
	root, datadir, cnfDir, sock, defaults string
	mariadb, dump, restart                string
	sql                                   func(q string) string
}

func startRealDB(t *testing.T) *realDB {
	t.Helper()
	if os.Getenv("TURBO_E2E_MARIADB") != "1" {
		t.Skip("set TURBO_E2E_MARIADB=1 to run against a real MariaDB")
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root (mariadbd --user=root)")
	}
	for _, b := range []string{"mariadbd", "mariadb", "mariadb-admin", "mariadb-install-db", "mariadb-binlog", "mariadb-dump"} {
		if _, err := exec.LookPath(b); err != nil {
			t.Skipf("%s not installed", b)
		}
	}
	look := func(n string) string { p, _ := exec.LookPath(n); return p }
	d := &realDB{root: t.TempDir()}
	d.datadir, d.cnfDir, d.sock = filepath.Join(d.root, "data"), filepath.Join(d.root, "my.cnf.d"), filepath.Join(d.root, "sock")
	d.defaults = filepath.Join(d.root, "my.cnf")
	os.MkdirAll(d.cnfDir, 0o755)
	os.WriteFile(d.defaults, []byte(fmt.Sprintf("[mysqld]\ndatadir=%s\nsocket=%s\nskip-networking\nuser=root\npid-file=%s/pid\n[client]\nsocket=%s\n!includedir %s\n",
		d.datadir, d.sock, d.root, d.sock, d.cnfDir)), 0o644)
	if out, err := exec.Command("mariadb-install-db", "--no-defaults", "--datadir="+d.datadir, "--user=root", "--auth-root-authentication-method=socket").CombinedOutput(); err != nil {
		t.Fatalf("mariadb-install-db: %v\n%s", err, out)
	}
	bin := filepath.Join(d.root, "bin")
	os.MkdirAll(bin, 0o755)
	d.mariadb = filepath.Join(bin, "mariadb")
	os.WriteFile(d.mariadb, []byte(fmt.Sprintf("#!/bin/sh\nexec %s --defaults-file=%s \"$@\"\n", look("mariadb"), d.defaults)), 0o755)
	d.dump = filepath.Join(bin, "mariadb-dump")
	os.WriteFile(d.dump, []byte(fmt.Sprintf("#!/bin/sh\nexec %s --defaults-file=%s \"$@\"\n", look("mariadb-dump"), d.defaults)), 0o755)
	d.restart = filepath.Join(bin, "restart-db")
	os.WriteFile(d.restart, []byte(fmt.Sprintf(`#!/bin/sh
if [ -S %[2]s ]; then %[4]s --defaults-file=%[1]s shutdown; fi
for i in $(seq 1 100); do [ -S %[2]s ] || break; sleep 0.2; done
setsid %[3]s --defaults-file=%[1]s >> %[5]s/mariadbd.log 2>&1 < /dev/null &
for i in $(seq 1 150); do %[6]s --defaults-file=%[1]s -e 'select 1' >/dev/null 2>&1 && exit 0; sleep 0.2; done
echo "mariadbd did not come up" >&2; exit 1
`, d.defaults, d.sock, look("mariadbd"), look("mariadb-admin"), d.root, look("mariadb"))), 0o755)
	t.Cleanup(func() {
		exec.Command(look("mariadb-admin"), "--defaults-file="+d.defaults, "shutdown").Run()
		time.Sleep(time.Second)
	})
	if out, err := exec.Command("/bin/sh", d.restart).CombinedOutput(); err != nil {
		t.Fatalf("start mariadbd: %v\n%s", err, out)
	}
	d.sql = func(q string) string {
		t.Helper()
		out, err := exec.Command(d.mariadb, "-N", "-B", "-e", q).CombinedOutput()
		if err != nil {
			t.Fatalf("mariadb %q: %v\n%s", q, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	return d
}

func TestE2ERealMariaDBFullCopyAndRestore(t *testing.T) {
	d := startRealDB(t)
	sql := d.sql
	t.Logf("real MariaDB version: %s", sql("SELECT VERSION()"))

	sql("CREATE DATABASE turbo_db")
	sql("CREATE TABLE turbo_db.orders (id INT PRIMARY KEY AUTO_INCREMENT, note VARCHAR(100), blob_col BLOB) ENGINE=InnoDB")
	sql("CREATE TABLE turbo_db.audit (id INT AUTO_INCREMENT PRIMARY KEY, order_id INT)")
	sql("CREATE VIEW turbo_db.v_orders AS SELECT id, note FROM turbo_db.orders WHERE note LIKE 'row-%'")
	// objects are created the way Laravel migrations do: with the default database selected, unqualified names
	sql("USE turbo_db; CREATE TRIGGER trg_orders AFTER INSERT ON orders FOR EACH ROW INSERT INTO audit (order_id) VALUES (NEW.id)")
	sql("USE turbo_db; CREATE PROCEDURE p_count() SELECT COUNT(*) FROM orders")
	for i := 0; i < 5; i++ {
		sql(fmt.Sprintf("INSERT INTO turbo_db.orders (note, blob_col) VALUES ('row-%d', UNHEX('00FF10'))", i))
	}
	// something in another database that must stay untouched by everything below
	sql("CREATE DATABASE bystander")
	sql("CREATE TABLE bystander.t (id INT)")
	sql("INSERT INTO bystander.t VALUES (1)")

	ops := newFakeOps(t)
	pos := newFakePos(t, okScript)
	e := &bkEnv{t: t, ops: ops, pos: pos}
	os.MkdirAll(filepath.Join(e.posStorage(), "app"), 0o755)
	os.WriteFile(filepath.Join(e.posStorage(), "app", "x.txt"), []byte("x"), 0o644)
	e.a, _, _ = startAgentWith(t, ops, pos, func(a *Agent) {
		a.P.MariaDB = d.mariadb
		a.P.MariaDBDump = d.dump
		a.P.MyCnfDir = d.cnfDir
		a.P.BinlogDir = d.datadir
		a.P.DBRestart = d.restart
		a.BackupTick = 50 * time.Millisecond
		a.BackupNowTimeout = 30 * time.Second
		a.BackupStepTimeout = 30 * time.Second
		a.DBVerifyTimeout = 60 * time.Second
		a.FullChunkSize = 2048
	})

	ops.bk.setWish(true, "ep-real", 30)
	e.mustSucceed("ep-real", "backup.enable", `{"interval_minutes": 30}`)
	e.mustSucceed("apply-real", "backup.apply_config", "")
	e.waitBackup("active", func(b map[string]any) bool { return b["state"] == "active" })

	// first full copy right after the epoch is active
	dbCopy := e.waitFulls("db", 1)[0]
	filesCopy := e.waitFulls("files", 1)[0]
	if len(dbCopy.joined) <= 2048 {
		t.Logf("note: dump is only %d bytes (one chunk)", len(dbCopy.joined))
	}
	t.Logf("db copy: %d bytes, %d chunks, binlog %s pos %d, gtid %s", len(dbCopy.joined), dbCopy.chunks, dbCopy.binlogFile, dbCopy.binlogPos, dbCopy.gtid)
	if dbCopy.binlogFile == "" || dbCopy.binlogPos == 0 || !strings.HasPrefix(dbCopy.gtid, "[") {
		t.Fatalf("header fields: %+v", dbCopy)
	}
	if len(filesCopy.joined) == 0 {
		t.Fatal("files copy empty")
	}
	dump := string(gunzip(t, dbCopy.joined))
	if strings.Contains(dump, "CREATE DATABASE") || strings.Contains(dump, "\nUSE `turbo_db`") {
		t.Error("the dump must not contain CREATE DATABASE / USE")
	}
	for _, want := range []string{"CREATE TABLE `orders`", "v_orders", "trg_orders", "p_count", "0x"} {
		if !strings.Contains(dump, want) {
			t.Errorf("dump lacks %q", want)
		}
	}

	// the dump text: where does gtid_slave_pos sit?
	for i, ln := range strings.Split(dump, "\n") {
		if strings.Contains(ln, "gtid_slave_pos") {
			t.Logf("gtid_slave_pos is on line %d of %d: %s", i+1, strings.Count(dump, "\n"), ln)
		}
	}

	// views: report how the dump spells the view's table references
	var viewLine string
	for _, ln := range strings.Split(dump, "\n") {
		if strings.Contains(ln, "VIEW") && strings.Contains(ln, "v_orders") && strings.Contains(ln, "AS") {
			viewLine = ln
		}
	}
	qualified := strings.Contains(viewLine, "`turbo_db`.")
	t.Logf("VIEW QUALIFIED WITH turbo_db: %v\nview line: %.400s", qualified, viewLine)

	// imports into a differently named database; later changes in turbo_db must not leak into it
	sql("INSERT INTO turbo_db.orders (note) VALUES ('row-after-dump')")
	sql("CREATE DATABASE other_db")
	dumpFile := filepath.Join(d.root, "copy.sql.gz")
	os.WriteFile(dumpFile, dbCopy.joined, 0o600)
	if out, err := exec.Command("/bin/sh", "-c", fmt.Sprintf("gzip -dc %s | %s other_db", dumpFile, d.mariadb)).CombinedOutput(); err != nil {
		t.Fatalf("import into other_db: %v\n%s", err, out)
	}
	if got := sql("SELECT COUNT(*) FROM other_db.orders"); got != "5" {
		t.Fatalf("other_db.orders: %s", got)
	}
	viewCount := sql("SELECT COUNT(*) FROM other_db.v_orders")
	t.Logf("other_db.v_orders count = %s (5 = reads other_db, 6 = reads turbo_db)", viewCount)
	if viewCount != "5" && !qualified {
		t.Errorf("view result %s", viewCount)
	}
	if viewCount == "6" {
		t.Errorf("REPORT: the view of the dump points to turbo_db when imported into another database")
	}
	if got := sql("SELECT COUNT(*) FROM other_db.audit"); got == "" {
		t.Error("trigger table missing")
	}

	// 8.3: a copy made while the binary log has transactions: its Gtid_list is the dump's gtid
	e.mustSucceed("full-2", "backup.full_now", `{"kinds":["db"]}`)
	second := e.waitFulls("db", 2)[1]
	t.Logf("second db copy: binlog %s pos %d gtid %s", second.binlogFile, second.binlogPos, second.gtid)
	ev := sql(fmt.Sprintf("SHOW BINLOG EVENTS IN '%s' LIMIT 5", second.binlogFile))
	if second.gtid == "[]" || !strings.Contains(ev, second.gtid) {
		t.Errorf("Gtid_list of %s does not equal the dump's gtid %s:\n%s", second.binlogFile, second.gtid, ev)
	}

	// a piece after the copy continues the chain
	sql("INSERT INTO turbo_db.orders (note) VALUES ('row-piece')")
	e.mustSucceed("now-1", "backup.now", "")
	checkPieces(t, e.waitStored(1))

	// ---- restore with the db copy: first break the shop database ----
	sql("DROP TABLE turbo_db.audit")
	sql("DELETE FROM turbo_db.orders")
	sql("CREATE TABLE turbo_db.junk (id INT)")
	sql("CREATE VIEW turbo_db.v_junk AS SELECT id FROM turbo_db.junk")
	e.ops.onFinishing = func(id string) {
		if id == "rs-real" {
			e.ops.bk.setWish(true, "rs-real", 30)
		}
	}
	e.restoreCmd("rs-real", "r-real", dbCopy.joined)
	e.ops.waitFinished(t, "rs-real")
	f := e.ops.finished("rs-real")
	if f.Data["status"] != "succeeded" {
		t.Fatalf("%+v\n%v", f.Data, logsOf(e.ops.evs("rs-real")))
	}
	if got := sql("SELECT COUNT(*) FROM turbo_db.orders"); got != "5" {
		t.Fatalf("orders after restore: %s", got)
	}
	if got := sql("SELECT COUNT(*) FROM turbo_db.v_orders"); got != "5" {
		t.Fatalf("view after restore: %s", got)
	}
	if got := sql("SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA='turbo_db' AND TABLE_NAME IN ('junk','v_junk')"); got != "0" {
		t.Fatalf("old objects must be dropped, %s left", got)
	}
	if got := sql("SELECT COUNT(*) FROM turbo_db.audit"); got == "" {
		t.Fatal("audit table back")
	}
	if got := sql("SELECT HEX(blob_col) FROM turbo_db.orders LIMIT 1"); got != "00FF10" {
		t.Fatalf("hex blob: %s", got)
	}
	if got := sql("SELECT COUNT(*) FROM bystander.t"); got != "1" {
		t.Fatal("another database was touched")
	}
	if got := sql("SELECT @@sql_log_bin"); got != "1" {
		t.Fatalf("sql_log_bin of a new session: %s", got)
	}
	if n, _ := filepath.Glob(filepath.Join(e.a.P.RestoreSafetyDir(), "*.sql.gz")); len(n) != 1 {
		t.Fatalf("safety dumps: %v", n)
	}
	if l := e.ledger(); l.Epoch != "rs-real" {
		t.Fatalf("epoch after restore: %s", l.Epoch)
	}
	// the import was not written to the binary log (sql_log_bin=0): no DROP/CREATE of orders after the restore started
	e.waitBackup("new epoch active", func(b map[string]any) bool { return b["epoch"] == "rs-real" && b["state"] == "active" })
	e.waitFulls("db", 3) // the first full of the new epoch follows right after

	// ---- a broken restore file: rolled back from the safety dump ----
	sql("INSERT INTO turbo_db.orders (note) VALUES ('row-keep-me')")
	before := sql("SELECT COUNT(*) FROM turbo_db.orders")
	e.ops.onFinishing = nil
	e.restoreCmd("rs-bad", "r-bad", gz(t, "CREATE TABLE half (id INT);\nTHIS IS NOT SQL;\n"))
	e.ops.waitFinished(t, "rs-bad")
	f = e.ops.finished("rs-bad")
	if f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "put back") {
		t.Fatalf("%+v", f.Data)
	}
	if got := sql("SELECT COUNT(*) FROM turbo_db.orders"); got != before {
		t.Fatalf("rollback: %s rows, want %s", got, before)
	}
	if got := sql("SELECT COUNT(*) FROM turbo_db.v_orders"); got == "" {
		t.Fatal("view after rollback")
	}
	if got := sql("SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA='turbo_db' AND TABLE_NAME='half'"); got != "0" {
		t.Fatal("half-imported table must be gone")
	}
	if l := e.ledger(); l.Epoch != "rs-real" {
		t.Fatalf("a failed restore must not start an epoch: %s", l.Epoch)
	}
}
