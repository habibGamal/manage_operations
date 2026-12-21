package main

// Real MariaDB end-to-end test of backup.verify (protocol 9.1). Opt-in like the
// other e2e tests: TURBO_E2E_MARIADB=1 (root, mariadb-server installed).

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fingerprints runs the helper's expression for every base table of db with the
// session settings of the verify (and optionally extra ones) and returns table -> "rows/crc".
func fingerprints(t *testing.T, d *realDB, db, sessionExtra string) map[string]string {
	t.Helper()
	lines := strings.Split(d.sql(BuildVerifySchemaQuery(db)), "\n")
	tables, err := ParseVerifySchema(lines)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, tb := range tables {
		q := "SET SESSION time_zone='+00:00'; " + sessionExtra + BuildVerifyTableQuery(db, tb)
		res := exec.Command(d.mariadb, "--default-character-set=utf8mb4", "-N", "-B", "-e", q)
		b, err := res.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", q, err, b)
		}
		f := strings.Fields(strings.TrimSpace(string(b)))
		if len(f) != 2 {
			t.Fatalf("%s: %q", tb.Name, b)
		}
		out[tb.Name] = f[0] + "/" + f[1]
	}
	return out
}

func TestE2ERealMariaDBVerify(t *testing.T) {
	d := startRealDB(t)
	sql := d.sql
	t.Logf("real MariaDB version: %s", sql("SELECT VERSION()"))

	sql("CREATE DATABASE turbo_db DEFAULT CHARACTER SET utf8mb4")
	sql(`CREATE TABLE turbo_db.items (
		id INT PRIMARY KEY AUTO_INCREMENT, name VARCHAR(100), price DECIMAL(10,2), ratio DOUBLE, qty FLOAT,
		blob_col BLOB, bin4 BINARY(4), vbin VARBINARY(20), flags BIT(8), created TIMESTAMP NULL, happened DATETIME(6) NULL,
		note TEXT, js LONGTEXT, kind ENUM('a','b') NULL
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`)
	sql("CREATE TABLE turbo_db.empty_t (id INT, x VARCHAR(10))")
	sql("CREATE TABLE turbo_db.`odd``name` (`we ird` INT, `select` TEXT)")
	sql("CREATE VIEW turbo_db.v_items AS SELECT id, name FROM turbo_db.items")
	sql("SET SESSION time_zone='+00:00'; INSERT INTO turbo_db.items (name, price, ratio, qty, blob_col, bin4, vbin, flags, created, happened, note, js, kind) VALUES " +
		"('plain', 12.50, 3.14159, 1.1, UNHEX('00FF10'), 'ab', UNHEX('00'), b'10100101', '2026-12-19 01:02:03', '2026-12-19 01:02:03.123456', 'hello', '{\"a\":1}', 'a')," +
		"(NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL)," +
		"('', 0, 0, 0, '', '', '', b'0', '2000-01-01 00:00:00', '2000-01-01 00:00:00', '', '', 'b')," +
		"('N', 1, 1, 1, UNHEX('5C4E'), 'N', 'N', b'1', NULL, NULL, 'N', 'N', NULL)," +
		"('مرحبا 🍕 \\\\N # x', 99999999.99, -1e300, -0.5, UNHEX('FFFEFDFC'), UNHEX('00000000'), UNHEX('FF'), b'11111111', '2038-01-19 03:14:07', '1000-01-01 00:00:00', 'line1\nline2\ttab', 'q''uote', 'b')")
	sql("INSERT INTO turbo_db.`odd``name` VALUES (1, NULL), (NULL, 'x')")
	sql("CREATE DATABASE bystander")
	sql("CREATE TABLE bystander.t (id INT)")
	// the shop session zone must not matter
	sql("SET GLOBAL time_zone = '+05:00'")

	ops := newFakeOps(t)
	pos := newFakePos(t, okScript)
	e := &bkEnv{t: t, ops: ops, pos: pos}
	os.MkdirAll(filepath.Join(e.posStorage(), "app"), 0o755)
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
		a.FullOff = true
	})
	ops.bk.setWish(true, "ep-verify", 30)
	e.mustSucceed("ep-verify", "backup.enable", `{"interval_minutes": 30}`)
	e.mustSucceed("apply-verify", "backup.apply_config", "")
	e.waitBackup("active", func(b map[string]any) bool { return b["state"] == "active" })
	sql("SET GLOBAL time_zone = '+05:00'") // apply_config restarted mariadbd

	// activity after the epoch started, so the pieces carry data
	sql("INSERT INTO turbo_db.empty_t VALUES (1, 'a'), (2, NULL)")
	sql("DELETE FROM turbo_db.empty_t")
	sql("INSERT INTO turbo_db.empty_t VALUES (7, 'seven')")

	f := e.mustSucceed("verify-real", "backup.verify", `{}`)
	v := f.Data["verify"].(map[string]any)
	tabs := v["tables"].(map[string]any)
	t.Logf("verify payload: %+v", v)
	if len(tabs) != 3 || tabs["v_items"] != nil {
		t.Fatalf("tables must be the 3 base tables, no view: %v", tabs)
	}
	got := map[string]string{}
	for name, x := range tabs {
		m := x.(map[string]any)
		got[name] = strconv.FormatInt(int64(m["rows"].(float64)), 10) + "/" + strconv.FormatUint(uint64(m["crc"].(float64)), 10)
	}
	if got["items"][:2] != "5/" || got["empty_t"][:2] != "1/" || got["odd`name"][:2] != "2/" {
		t.Fatalf("row counts: %v", got)
	}
	if binlogs := strings.Fields(sql("SHOW BINARY LOGS")); len(binlogs) < 2 || binlogs[len(binlogs)-2] != v["snapshot_file"] {
		t.Fatalf("snapshot_file %v is not the newest binlog file: %v", v["snapshot_file"], binlogs)
	}
	if ts, err := time.Parse(time.RFC3339, v["taken_at"].(string)); err != nil || time.Since(ts) > time.Minute {
		t.Fatalf("taken_at %v", v["taken_at"])
	}

	// a piece (the file closed by the verify's FLUSH) was uploaded at once
	pieces := e.waitStored(1)
	checkPieces(t, pieces)
	last := pieces[len(pieces)-1]
	if last.file >= v["snapshot_file"].(string) {
		t.Errorf("piece %s must sort before the snapshot file %v", last.file, v["snapshot_file"])
	}

	// the same expression on the unchanged shop database (nothing was written since)
	if direct := fingerprints(t, d, "turbo_db", ""); fmt.Sprint(direct) != fmt.Sprint(got) {
		t.Fatalf("direct run differs from the payload:\n%v\n%v", direct, got)
	}

	// the same data in another database (what the server's shadow does)
	sql("CREATE DATABASE shadow_db DEFAULT CHARACTER SET utf8mb4")
	dumpCmd := fmt.Sprintf("%s --hex-blob --default-character-set=utf8mb4 --skip-triggers turbo_db | %s --default-character-set=utf8mb4 shadow_db", d.dump, d.mariadb)
	if out, err := exec.Command("/bin/sh", "-c", dumpCmd).CombinedOutput(); err != nil {
		t.Fatalf("copy into shadow_db: %v\n%s", err, out)
	}
	shadow := fingerprints(t, d, "shadow_db", "")
	if fmt.Sprint(shadow) != fmt.Sprint(got) {
		t.Fatalf("shadow differs from the shop's payload:\n%v\n%v", shadow, got)
	}
	// sql_mode of the other side must not change anything (the NULL marker is a hex literal)
	if nb := fingerprints(t, d, "shadow_db", "SET SESSION sql_mode=CONCAT(@@sql_mode,',NO_BACKSLASH_ESCAPES'); "); fmt.Sprint(nb) != fmt.Sprint(got) {
		t.Fatalf("NO_BACKSLASH_ESCAPES changes the result:\n%v\n%v", nb, got)
	}

	// a changed value is seen
	sql("UPDATE shadow_db.items SET note = NULL WHERE name = ''")
	if bad := fingerprints(t, d, "shadow_db", ""); bad["items"] == got["items"] || bad["empty_t"] != got["empty_t"] {
		t.Fatalf("a changed cell must change that table only: %v", bad)
	}
	sql("UPDATE shadow_db.items SET note = '' WHERE name = ''")
	if again := fingerprints(t, d, "shadow_db", ""); again["items"] != got["items"] {
		t.Fatalf("NULL and the empty string must differ, restoring must match: %v", again)
	}
	if n := sql("SELECT COUNT(*) FROM bystander.t"); n != "0" {
		t.Fatal("bystander touched")
	}
	if l := sql("SELECT @@global.read_only, (SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE COMMAND <> 'Daemon' AND ID <> CONNECTION_ID() AND INFO LIKE '%READ LOCK%')"); l != "0\t0" {
		t.Fatalf("lock left behind: %s", l)
	}
}
