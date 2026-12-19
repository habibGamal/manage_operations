package main

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newFullEnv is newBkEnv with full copies switched on, a tiny chunk size and
// a pre hook that runs before the agent starts.
func newFullEnv(t *testing.T, pre func(e *bkEnv), tune func(a *Agent)) *bkEnv {
	ops := newFakeOps(t)
	pos := newFakePos(t, okScript)
	db := newFakeDB(t, pos)
	e := &bkEnv{t: t, ops: ops, pos: pos, db: db}
	if pre != nil {
		pre(e)
	}
	e.a, _, _ = startAgentWith(t, ops, pos, func(a *Agent) {
		a.P.MyCnfDir = db.mycnf()
		a.BackupTick = 20 * time.Millisecond
		a.BackupRecheck = 60 * time.Millisecond
		a.BackupNowTimeout = 3 * time.Second
		a.BackupStepTimeout = 3 * time.Second
		a.DBVerifyTimeout = 2 * time.Second
		a.DBVerifyDelay = 20 * time.Millisecond
		a.FullChunkSize = 1024
		a.FullMaxFails = 6
		a.FullStartWait = 10 * time.Second
		a.RestoreDLFails = 6
		if tune != nil {
			tune(a)
		}
	})
	return e
}

func (e *bkEnv) waitFulls(kind string, n int) []*srvFull {
	e.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if got := e.ops.fl.completed(kind); len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("timeout waiting for %d complete %q copies; server has %d items; last hb %v", n, kind, len(e.ops.fl.all()), e.backupHB())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *bkEnv) posStorage() string { return filepath.Join(e.pos.pos, "larament", "storage") }

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func TestFullCopyFirstRightAfterActivation(t *testing.T) {
	e := newFullEnv(t, func(e *bkEnv) {
		os.MkdirAll(filepath.Join(e.posStorage(), "app", "public"), 0o755)
		os.MkdirAll(filepath.Join(e.posStorage(), "logs", "shifts"), 0o755)
		os.WriteFile(filepath.Join(e.posStorage(), "app", "public", "logo.txt"), []byte("logo"), 0o644)
		os.WriteFile(filepath.Join(e.posStorage(), "logs", "shifts", "s1.log"), []byte("shift"), 0o644)
		os.WriteFile(filepath.Join(e.posStorage(), "logs", "laravel.log"), []byte("not backed up"), 0o644)
		e.ops.fl.chunkDelay = 15 * time.Millisecond
	}, nil)
	e.enableAndActivate("ep-1", 30)

	dbs := e.waitFulls("db", 1)
	files := e.waitFulls("files", 1)
	d, f := dbs[0], files[0]

	// db copy: whole-file sha, chunk math, header fields, made_at
	if sha(d.joined) != d.sha || d.chunks < 3 || int64(d.chunks) != (int64(len(d.joined))+1023)/1024 || d.chunkSize != 1024 {
		t.Fatalf("db copy: size %d chunks %d", len(d.joined), d.chunks)
	}
	if d.epoch != "ep-1" || d.binlogPos != 389 || d.gtid != "[0-1-100]" || d.rawSize <= int64(len(d.joined))/2 {
		t.Fatalf("db meta: %+v", d)
	}
	if d.binlogFile != "binlog.000003" { // 000001 restart, 000002 epoch start, 000003 --flush-logs of the dump
		t.Fatalf("binlog_file %s", d.binlogFile)
	}
	if mt, err := time.Parse(time.RFC3339, d.madeAt); err != nil || time.Since(mt) > time.Minute {
		t.Fatalf("made_at %q", d.madeAt)
	}
	sql := string(gunzip(t, d.joined))
	if !strings.Contains(sql, "CHANGE MASTER TO MASTER_LOG_FILE='binlog.000003'") || !strings.Contains(sql, "CREATE TABLE orders") {
		t.Fatalf("dump content: %.300s", sql)
	}
	// exact dump flags, database name last, no --databases
	want := "mariadb-dump --single-transaction --flush-logs --master-data=2 --gtid --routines --triggers --events --hex-blob --default-character-set=utf8mb4 turbo_db"
	if !strings.Contains(e.db.calls(), want+"\n") || strings.Contains(e.db.calls(), "--databases") {
		t.Fatalf("dump command not as in 8.3:\n%s", e.db.calls())
	}

	// files copy: tar.gz of storage/app and storage/logs/shifts only
	if f.binlogFile != "" || f.binlogPos != 0 || f.gtid != "" || f.rawSize != 0 || sha(f.joined) != f.sha {
		t.Fatalf("files meta: %+v", f)
	}
	tmp := filepath.Join(t.TempDir(), "f.tar.gz")
	os.WriteFile(tmp, f.joined, 0o600)
	out, err := exec.Command("tar", "-tzf", tmp).CombinedOutput()
	if err != nil {
		t.Fatalf("tar: %v %s", err, out)
	}
	if !strings.Contains(string(out), "storage/app/public/logo.txt") || !strings.Contains(string(out), "storage/logs/shifts/s1.log") || strings.Contains(string(out), "laravel.log") {
		t.Fatalf("tar content:\n%s", out)
	}

	// db before files; both confirmed, nothing left behind, nothing made twice
	items := e.ops.fl.all()
	if len(items) != 2 || items[0].kind != "db" || items[1].kind != "files" {
		t.Fatalf("order: %+v", items)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(e.ledger().FullsInProgress) != 0 || len(e.ledger().Fulls) != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("ledger: %+v", e.ledger())
		}
		time.Sleep(10 * time.Millisecond)
	}
	ents, _ := os.ReadDir(e.a.P.FullTmpDir())
	if len(ents) != 0 {
		t.Fatalf("temp files left: %v", ents)
	}
	if disk, err := loadLedger(e.a.P.LedgerFile()); err != nil || len(disk.Fulls) != 2 || disk.Fulls[0].ID != d.id {
		t.Fatalf("ledger file: %+v %v", disk, err)
	}

	// heartbeat additions (8.5)
	hb := e.waitBackup("last_full", func(b map[string]any) bool { return b["last_full"] != nil && b["full_upload"] == nil })
	lf := hb["last_full"].(map[string]any)
	if hb["db_name"] != "turbo_db" || lf["kind"] != "files" || lf["id"] != f.id || lf["size"].(float64) != float64(len(f.joined)) || lf["made_at"] == nil {
		t.Fatalf("heartbeat: %v", hb)
	}
	nx, err := time.Parse(time.RFC3339, hb["next_full_at"].(string))
	if err != nil || nx.Before(time.Now().Add(5*24*time.Hour)) {
		t.Fatalf("next_full_at %v %v", hb["next_full_at"], err)
	}
	sawUpload := false
	e.ops.mu.Lock()
	for _, h := range e.ops.hbs {
		b, _ := h["backup"].(map[string]any)
		if u, ok := b["full_upload"].(map[string]any); ok && u["kind"] != nil && u["chunks"].(float64) > 1 {
			sawUpload = true
		}
	}
	e.ops.mu.Unlock()
	if !sawUpload {
		t.Error("no heartbeat showed full_upload")
	}

	// the dump came from a snapshot taken under the mutex, and piece cycles still work afterwards
	e.db.insert(2)
	e.mustSucceed("now-1", "backup.now", "")
	checkPieces(t, e.waitStored(1))
	time.Sleep(300 * time.Millisecond)
	if n := len(e.ops.fl.all()); n != 2 {
		t.Fatalf("no new copy is due, found %d", n)
	}
}

func TestFullResumeSendsOnlyMissingChunks(t *testing.T) {
	e := newFullEnv(t, func(e *bkEnv) {
		e.ops.fl.dropChunk = 2 // the connection dies while chunk 2 is in flight
	}, nil)
	e.enableAndActivate("ep-1", 30)
	e.waitFulls("db", 1)
	e.ops.fl.mu.Lock()
	defer e.ops.fl.mu.Unlock()
	counts := map[fullPut]int{}
	for _, p := range e.ops.fl.puts {
		counts[p]++
	}
	d := e.ops.fl.items[0]
	for n := 0; n < d.chunks; n++ {
		c := counts[fullPut{d.id, n}]
		if (n == 2 && c != 2) || (n != 2 && c != 1) {
			t.Errorf("chunk %d was sent %d time(s)", n, c)
		}
	}
	if e.ops.fl.posts < 1 || e.ops.fl.items[0].id != "full-1" {
		t.Fatal("registration")
	}
	posts := 0
	for _, it := range e.ops.fl.items {
		if it.kind == "db" {
			posts++
		}
	}
	if posts != 1 {
		t.Fatalf("a resumed upload must reuse the copy, server has %d db items", posts)
	}
	if e.ops.fl.gets < 1 {
		t.Error("the agent must ask GET /backup/fulls/{id} before resending")
	}
}

func TestFullResumeAfterAgentRestart(t *testing.T) {
	// A ledger written by an earlier run: a made copy, chunks 0 and 1 already on the server.
	var data []byte
	var transfer FullTransfer
	e := newFullEnv(t, func(e *bkEnv) {
		data = bytes.Repeat([]byte("0123456789abcdef"), 200) // 3200 bytes = 4 chunks of 1024
		e.ops.bk.setWish(true, "ep-r", 30)
		e.db.flag("fake", false)
		os.WriteFile(filepath.Join(e.db.dir, "state", "active"), nil, 0o644)
		os.WriteFile(filepath.Join(e.db.dir, "state", "cur"), []byte("2\n"), 0o644)
		for _, n := range []string{"binlog.000001", "binlog.000002"} {
			os.WriteFile(filepath.Join(e.db.binlogs(), n), []byte("HEADER "+n+"\n"), 0o644)
			os.WriteFile(filepath.Join(e.db.dir, "state", "gtid."+n), []byte("[0-1-100]\n"), 0o644)
		}
		srv := &srvFull{id: "full-1", epoch: "ep-r", kind: "db", sha: sha(data), size: int64(len(data)), chunkSize: 1024, chunks: 4,
			madeAt: time.Now().UTC().Format(time.RFC3339), parts: map[int][]byte{0: data[:1024], 1: data[1024:2048]}, status: "uploading"}
		e.ops.fl.items = []*srvFull{srv}
		transfer = FullTransfer{LocalID: "loc1", ID: "full-1", Kind: "db", Epoch: "ep-r", Path: filepath.Join(e.db.dir, "tmp-full.sql.gz"),
			Sha256: sha(data), Size: int64(len(data)), ChunkSize: 1024, Chunks: 4, ChunksSent: 2, BinlogFile: "binlog.000002", BinlogPos: 389, GtidPos: "[0-1-100]",
			MadeAt: srv.madeAt}
		os.WriteFile(transfer.Path, data, 0o600)
	}, func(a *Agent) {
		l := newLedger()
		l.Enabled, l.Epoch, l.IntervalMinutes, l.EpochFirstFile = true, "ep-r", 30, "binlog.000002"
		l.FullsInProgress = []FullTransfer{transfer}
		l.Fulls = []FullDone{{Kind: kindFiles, ID: "f0", Epoch: "ep-r", MadeAt: time.Now().UTC().Format(time.RFC3339)}}
		l.FilesPending = false
		if err := saveLedger(a.P.LedgerFile(), l); err != nil {
			t.Fatal(err)
		}
	})
	got := e.waitFulls("db", 1)
	if string(got[0].joined) != string(data) {
		t.Fatal("joined file differs")
	}
	e.ops.fl.mu.Lock()
	defer e.ops.fl.mu.Unlock()
	if len(e.ops.fl.puts) != 2 || e.ops.fl.puts[0].n != 2 || e.ops.fl.puts[1].n != 3 {
		t.Fatalf("only the missing chunks 2 and 3 may be sent, got %+v", e.ops.fl.puts)
	}
	if e.ops.fl.posts != 0 {
		t.Fatalf("no new registration for a known id (%d POSTs)", e.ops.fl.posts)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(transfer.Path); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("temp file must be deleted after the server confirmed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestFullRestartWithMissingTempFileMakesNewCopy(t *testing.T) {
	var transfer FullTransfer
	e := newFullEnv(t, func(e *bkEnv) {
		e.ops.bk.setWish(true, "ep-r", 30)
		os.WriteFile(filepath.Join(e.db.dir, "state", "active"), nil, 0o644)
		os.WriteFile(filepath.Join(e.db.dir, "state", "cur"), []byte("2\n"), 0o644)
		for _, n := range []string{"binlog.000001", "binlog.000002"} {
			os.WriteFile(filepath.Join(e.db.binlogs(), n), []byte("HEADER "+n+"\n"), 0o644)
			os.WriteFile(filepath.Join(e.db.dir, "state", "gtid."+n), []byte("[0-1-100]\n"), 0o644)
		}
		transfer = FullTransfer{LocalID: "loc1", ID: "full-9", Kind: "db", Epoch: "ep-r", Path: filepath.Join(e.db.dir, "gone.sql.gz"), Sha256: strings.Repeat("a", 64), Size: 10, ChunkSize: 1024, Chunks: 1}
	}, func(a *Agent) {
		l := newLedger()
		l.Enabled, l.Epoch, l.IntervalMinutes, l.EpochFirstFile = true, "ep-r", 30, "binlog.000002"
		l.FullsInProgress = []FullTransfer{transfer}
		saveLedger(a.P.LedgerFile(), l)
	})
	d := e.waitFulls("db", 1)[0]
	if d.id == "full-9" || len(e.ledger().FullsInProgress) > 1 {
		t.Fatalf("%+v", d)
	}
}

func TestFullShaMismatchOnCompleteMakesANewCopy(t *testing.T) {
	e := newFullEnv(t, func(e *bkEnv) { e.ops.fl.badCompleteSha = true }, nil)
	e.enableAndActivate("ep-1", 30)
	got := e.waitFulls("db", 1)
	items := e.ops.fl.all()
	if len(items) < 2 || items[0].status != "failed" || items[0].kind != "db" {
		t.Fatalf("expected the first db copy to fail and a new one to follow: %+v", items)
	}
	if got[0].id == items[0].id || got[0].sha == items[0].sha {
		t.Fatal("the retry must be a new dump, not the failed file")
	}
	if _, err := os.Stat(filepath.Join(e.a.P.FullTmpDir(), "full-"+items[0].id)); err == nil {
		t.Fatal("failed copy's temp file must be deleted")
	}
}

func TestFullProtocolErrorsDropTheCopy(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fakeFulls)
	}{
		{"wrong_epoch", func(f *fakeFulls) { f.postErr, f.postErrCode = 409, "wrong_epoch" }},
		{"chunk_conflict", func(f *fakeFulls) { f.chunkErr, f.chunkErrCode = 409, "chunk_conflict" }},
		{"bad_chunk_size", func(f *fakeFulls) { f.chunkErr, f.chunkErrCode = 422, "bad_chunk_size" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newFullEnv(t, func(e *bkEnv) { c.setup(e.ops.fl) }, nil)
			e.enableAndActivate("ep-1", 30)
			got := e.waitFulls("db", 1)
			if len(got) != 1 {
				t.Fatal(got)
			}
			// the first dump was dropped and a second one was made (its temp file is gone, the ledger is clean)
			dumps := strings.Count(e.db.calls(), "mariadb-dump ")
			if dumps < 2 {
				t.Fatalf("%s: expected a new dump after the error, calls:\n%s", c.name, e.db.calls())
			}
			deadline := time.Now().Add(5 * time.Second)
			for len(e.ledger().FullsInProgress) != 0 {
				if time.Now().After(deadline) {
					t.Fatalf("%+v", e.ledger().FullsInProgress)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func TestFullDumpFailureIsReportedAndRetried(t *testing.T) {
	e := newFullEnv(t, func(e *bkEnv) { e.db.flag("dump_fail", true) }, nil)
	e.enableAndActivate("ep-1", 30)
	hb := e.waitBackup("dump error", func(b map[string]any) bool {
		s, _ := b["last_error"].(string)
		return strings.Contains(s, "mariadb-dump") && strings.Contains(s, "Access denied")
	})
	if hb["last_full"] != nil || hb["state"] == "chain_mismatch" {
		t.Fatalf("%v", hb)
	}
	e.db.flag("dump_fail", false)
	e.waitFulls("db", 1)
	e.waitBackup("error cleared", func(b map[string]any) bool { return b["last_error"] == nil })

	// a dump without the CHANGE MASTER lines is an error too
	e.db.flag("dump_noheader", true)
	if f := e.cmd("full-bad", "backup.full_now", `{"kinds":["db"]}`); f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "CHANGE MASTER") {
		t.Fatalf("%+v", f.Data)
	}
}

func TestFullNowCommand(t *testing.T) {
	e := newFullEnv(t, func(e *bkEnv) {
		os.MkdirAll(filepath.Join(e.posStorage(), "app"), 0o755)
		os.WriteFile(filepath.Join(e.posStorage(), "app", "a"), []byte("a"), 0o644)
	}, func(a *Agent) { a.FullOff = true })

	// refused while backup is off
	if f := e.cmd("fn-off", "backup.full_now", `{"kinds":["db"]}`); f.Data["status"] != "failed" {
		t.Fatalf("%+v", f.Data)
	}
	e.enableAndActivate("ep-1", 30)
	if n := len(e.ops.fl.all()); n != 0 {
		t.Fatalf("FullOff: no scheduled copy expected, got %d", n)
	}
	f := e.mustSucceed("fn-1", "backup.full_now", `{"kinds":["files","db"]}`)
	if m := f.Data["message"].(string); !strings.Contains(m, "upload has started") {
		t.Fatalf("message: %s", m)
	}
	e.waitFulls("db", 1)
	e.waitFulls("files", 1)
	items := e.ops.fl.all()
	if items[0].kind != "db" || items[1].kind != "files" {
		t.Fatalf("db must go before files: %+v", items)
	}
	// only db this time
	e.mustSucceed("fn-2", "backup.full_now", `{"kinds":["db"]}`)
	e.waitFulls("db", 2)
	if n := len(e.ops.fl.completed("files")); n != 1 {
		t.Fatalf("files copies: %d", n)
	}
	// the last 10 are kept in the ledger
	if n := len(e.ledger().Fulls); n != 3 {
		t.Fatalf("ledger fulls: %d", n)
	}
	// bad args
	if f := e.cmd("fn-3", "backup.full_now", `{"kinds":["tapes"]}`); f.Data["status"] != "failed" {
		t.Fatalf("%+v", f.Data)
	}
}

func TestFullSettingsFromEnableAndHead(t *testing.T) {
	e := newFullEnv(t, nil, func(a *Agent) { a.FullOff = true })
	e.ops.bk.setWish(true, "ep-1", 30)
	e.mustSucceed("ep-1", "backup.enable", `{"interval_minutes": 30, "full_every_days": 3, "full_hour": 4}`)
	if l := e.ledger(); l.FullEveryDays != 3 || l.FullHour != 4 {
		t.Fatalf("%+v", l)
	}
	// defaults 7 / 3 when the args are missing
	e.ops.bk.setWish(true, "ep-2", 30)
	e.mustSucceed("ep-2", "backup.enable", `{"interval_minutes": 30}`)
	if l := e.ledger(); l.FullEveryDays != 7 || l.FullHour != 3 {
		t.Fatalf("%+v", l)
	}
	// the head's values win
	e.ops.bk.set(func(s *fakeBackup) { s.fullDays, s.fullHour = 2, 5 })
	deadline := time.Now().Add(10 * time.Second)
	for {
		if l := e.ledger(); l.FullEveryDays == 2 && l.FullHour == 5 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("head settings not followed: %+v", e.ledger())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ---- restore (8.8) ----

func gz(t *testing.T, s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	io.WriteString(w, s)
	w.Close()
	return b.Bytes()
}

func (e *bkEnv) restoreCmd(id, restoreID string, data []byte) {
	e.ops.fl.set(func(f *fakeFulls) { f.restores[restoreID] = data })
	e.ops.enqueue(e.ops.s.envelope(cmdPayloadArgs(id, "backup.restore", map[string]any{
		"restore_id": restoreID, "size": len(data), "sha256": sha(data)})))
}

func (e *bkEnv) imports() (sql, dbs []string) {
	ents, _ := filepath.Glob(filepath.Join(e.db.dir, "imports", "*.sql"))
	for _, p := range ents {
		b, _ := os.ReadFile(p)
		d, _ := os.ReadFile(strings.TrimSuffix(p, ".sql") + ".db")
		sql, dbs = append(sql, string(b)), append(dbs, strings.TrimSpace(string(d)))
	}
	return
}

func TestRestoreHappyPathNewEpochAndHold(t *testing.T) {
	e := newFullEnv(t, nil, func(a *Agent) { a.FullOff = true })
	e.enableAndActivate("ep-old", 30)
	e.db.insert(2)

	noise := make([]byte, 600)
	rand.Read(noise)
	restore := gz(t, "-- restore file\nCREATE TABLE orders (id int);\nINSERT INTO orders VALUES (1);\n-- "+hex.EncodeToString(noise)+"\n")
	e.ops.fl.set(func(f *fakeFulls) { f.cutAt = 300 }) // the first download is cut after 300 bytes

	// the server learns the new epoch when it stores `finished` (before the agent may upload)
	var firstPieceEpochOK bool
	e.ops.onFinishing = func(id string) {
		if id == "rs-1" {
			e.ops.bk.setWish(true, "rs-1", 30)
			e.ops.bk.set(func(s *fakeBackup) {
				s.onPut = func(s *fakeBackup) {
					// runs at the first upload after the restore: the finished event must be stored already
					firstPieceEpochOK = e.ops.finished("rs-1") != nil
				}
			})
		}
	}
	e.restoreCmd("rs-1", "r-77", restore)
	e.ops.waitFinished(t, "rs-1")
	f := e.ops.finished("rs-1")
	if f.Data["status"] != "succeeded" {
		t.Fatalf("%+v\n%v", f.Data, logsOf(e.ops.evs("rs-1")))
	}
	got := fmt.Sprint(stepsOf(e.ops.evs("rs-1")))
	for _, k := range []string{"backup", "maintenance_on", "download", "safety_dump", "import", "maintenance_off", "health"} {
		if !strings.Contains(got, "{"+k+" ") {
			t.Errorf("step %s missing: %s", k, got)
		}
	}
	order := []string{}
	for _, s := range stepsOf(e.ops.evs("rs-1")) {
		if s.status == "started" {
			order = append(order, s.key)
		}
	}
	if fmt.Sprint(order) != "[backup maintenance_on download safety_dump import maintenance_off health]" {
		t.Fatalf("order: %v", order)
	}

	// download resumed with a Range header after the cut
	e.ops.fl.mu.Lock()
	rg := append([]string(nil), e.ops.fl.dlRange...)
	e.ops.fl.mu.Unlock()
	if len(rg) != 2 || rg[0] != "" || rg[1] != "bytes=300-" {
		t.Fatalf("download requests: %q", rg)
	}

	// safety dump kept, import: drop script then the file, with sql_log_bin=0, into turbo_db
	ents, _ := os.ReadDir(e.a.P.RestoreSafetyDir())
	if len(ents) != 1 {
		t.Fatalf("safety dumps: %v", ents)
	}
	sql, dbs := e.imports()
	if len(sql) != 2 || !strings.Contains(sql[0], "DROP VIEW IF EXISTS `turbo_db`.`v_orders`") || !strings.Contains(sql[0], "DROP TABLE IF EXISTS `turbo_db`.`orders`") ||
		!strings.Contains(sql[0], "sql_log_bin=0") {
		t.Fatalf("drop script: %v", sql)
	}
	if !strings.HasPrefix(sql[1], "SET SESSION sql_log_bin=0;\n") || !strings.Contains(sql[1], "-- restore file") || dbs[1] != "turbo_db" {
		t.Fatalf("import: %.200q db=%v", sql[1], dbs)
	}
	if !strings.Contains(e.pos.calls(), "artisan down") || !strings.Contains(e.pos.calls(), "artisan up") {
		t.Fatalf("maintenance not toggled:\n%s", e.pos.calls())
	}
	// temp download is gone
	if m, _ := filepath.Glob(filepath.Join(e.a.P.FullTmpDir(), "restore-*")); len(m) != 0 {
		t.Fatalf("download left behind: %v", m)
	}

	// new epoch = the command id; uploads begin only after the server stored `finished`
	l := e.ledger()
	if l.Epoch != "rs-1" || !l.Enabled {
		t.Fatalf("ledger: epoch %q", l.Epoch)
	}
	e.waitBackup("new epoch uploads", func(b map[string]any) bool { return b["epoch"] == "rs-1" && b["last_confirmed_seq"].(float64) >= 1 })
	e.ops.bk.mu.Lock()
	defer e.ops.bk.mu.Unlock()
	if !firstPieceEpochOK {
		t.Fatal("a piece was uploaded before the server stored the finished event")
	}
	for _, p := range e.ops.bk.pieces {
		if p.epoch != "rs-1" {
			t.Fatalf("piece of epoch %s after the restore", p.epoch)
		}
	}
	if e.ledger().HoldEpoch != "" {
		t.Fatal("hold must be released")
	}
}

func TestRestoreImportFailureRollsBackFromSafetyDump(t *testing.T) {
	e := newFullEnv(t, nil, func(a *Agent) { a.FullOff = true })
	e.enableAndActivate("ep-old", 30)
	bad := gz(t, "CREATE TABLE ok (id int);\nBROKEN STATEMENT;\n")
	e.restoreCmd("rs-bad", "r-bad", bad)
	e.ops.waitFinished(t, "rs-bad")
	f := e.ops.finished("rs-bad")
	if f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "safety dump") {
		t.Fatalf("%+v", f.Data)
	}
	sql, dbs := e.imports()
	// drop, failing import, drop again, safety dump back
	if len(sql) != 4 || !strings.Contains(sql[1], "BROKEN") || strings.Contains(sql[3], "BROKEN") || !strings.Contains(sql[3], "CREATE TABLE orders") || dbs[3] != "turbo_db" {
		t.Fatalf("imports (%d): %q", len(sql), dbs)
	}
	steps := fmt.Sprint(stepsOf(e.ops.evs("rs-bad")))
	for _, want := range []string{"{import failed}", "{rollback done}", "{maintenance_off done}"} {
		if !strings.Contains(steps, want) {
			t.Errorf("missing %s in %s", want, steps)
		}
	}
	// no new epoch after a failed restore
	if l := e.ledger(); l.Epoch != "ep-old" || l.HoldEpoch != "" {
		t.Fatalf("ledger epoch %q hold %q", l.Epoch, l.HoldEpoch)
	}
}

func TestRestoreRejectsWrongShaAndKeepsDatabaseUntouched(t *testing.T) {
	e := newFullEnv(t, nil, func(a *Agent) { a.FullOff = true })
	good := gz(t, "SELECT 1;\n")
	e.ops.fl.set(func(f *fakeFulls) { f.restores["r-x"] = good })
	e.ops.enqueue(e.ops.s.envelope(cmdPayloadArgs("rs-sha", "backup.restore", map[string]any{"restore_id": "r-x", "size": len(good), "sha256": strings.Repeat("0", 64)})))
	e.ops.waitFinished(t, "rs-sha")
	f := e.ops.finished("rs-sha")
	if f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "download") {
		t.Fatalf("%+v", f.Data)
	}
	if sql, _ := e.imports(); len(sql) != 0 {
		t.Fatalf("database touched: %v", sql)
	}
	if !strings.Contains(fmt.Sprint(stepsOf(e.ops.evs("rs-sha"))), "{maintenance_off done}") {
		t.Fatal("maintenance_off must always run")
	}
}

func cmdPayloadArgs(id, typ string, args map[string]any) map[string]any {
	p := cmdPayload(id, "nemis", typ, time.Now().Add(10*time.Minute))
	p["args"] = args
	return p
}
