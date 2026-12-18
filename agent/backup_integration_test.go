package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupEnableNeedsRestartApplyConfigActive(t *testing.T) {
	e := newBkEnv(t, nil)
	e.ops.bk.setWish(true, "ep-1", 7)

	// enable while the binary log is off -> needs_restart
	f := e.mustSucceed("ep-1", "backup.enable", `{"interval_minutes": 7, "ignored": [1,2]}`)
	if !strings.Contains(f.Data["message"].(string), "needs_restart") {
		t.Fatalf("message: %v", f.Data["message"])
	}
	hb := e.waitBackup("needs_restart", func(b map[string]any) bool { return b["state"] == "needs_restart" })
	if hb["enabled"] != true || hb["epoch"] != "ep-1" || hb["interval_minutes"].(float64) != 7 || hb["current_upload"] != nil {
		t.Fatalf("heartbeat: %v", hb)
	}
	if e.db.count("FLUSH BINARY LOGS") != 0 {
		t.Fatal("must not flush while the binary log is off")
	}
	if l := e.ledger(); l.EpochFirstFile != "" {
		t.Fatalf("epoch_first_file must wait for the activation: %q", l.EpochFirstFile)
	}

	// apply_config: db_config, db_restart, db_verify
	f = e.mustSucceed("apply-1", "backup.apply_config", "")
	steps := fmt.Sprint(stepsOf(e.ops.evs("apply-1")))
	want := fmt.Sprint([]stepEv{{"db_config", "started"}, {"db_config", "done"}, {"db_restart", "started"}, {"db_restart", "done"}, {"db_verify", "started"}, {"db_verify", "done"}})
	if steps != want {
		t.Fatalf("steps:\n got %s\nwant %s", steps, want)
	}
	cnf, err := os.ReadFile(filepath.Join(e.db.mycnf(), "turbo-backup.cnf"))
	if err != nil || string(cnf) != myCnfContent("turbo_db", "/var/lib/mysql") {
		t.Fatalf("cnf: %q %v", cnf, err)
	}
	e.waitBackup("active", func(b map[string]any) bool { return b["state"] == "active" })
	// the restart opened binlog.000001, the epoch's own FLUSH opened 000002
	if l := e.ledger(); l.EpochFirstFile != "binlog.000002" {
		t.Fatalf("epoch_first_file = %q", l.EpochFirstFile)
	}

	// pieces in order, matching chain
	e.db.insert(3)
	e.mustSucceed("now-1", "backup.now", "")
	e.db.insert(5)
	e.mustSucceed("now-2", "backup.now", "")
	e.db.insert(0)
	e.mustSucceed("now-3", "backup.now", "")
	ps := e.waitStored(3)
	checkPieces(t, ps)
	if len(ps) != 3 || ps[0].file != "binlog.000002" || ps[1].file != "binlog.000003" || ps[2].file != "binlog.000004" {
		t.Fatalf("pieces: %+v", ps)
	}
	if ps[0].from != "[0-1-100]" || ps[0].to != "[0-1-103]" || ps[1].to != "[0-1-108]" {
		t.Fatalf("gtids: %s %s / %s %s", ps[0].from, ps[0].to, ps[1].from, ps[1].to)
	}
	if string(gunzip(t, ps[0].body)) != string(e.db.read("binlog.000002")) {
		t.Fatal("piece 1 does not decompress to the binlog file")
	}
	if ps[0].rawSize != fmt.Sprint(len(e.db.read("binlog.000002"))) {
		t.Fatalf("X-Raw-Size %s", ps[0].rawSize)
	}
	hb = e.waitBackup("3 confirmed", func(b map[string]any) bool { return b["last_confirmed_seq"].(float64) == 3 })
	if hb["waiting_pieces"].(float64) != 0 || hb["state"] != "active" || hb["binlog_file"] != "binlog.000005" || hb["last_error"] != nil || hb["last_confirmed_at"] == nil {
		t.Fatalf("heartbeat: %v", hb)
	}
	l := e.ledger()
	if l.Chain != ps[2].chain || l.LastConfirmedSeq != 3 {
		t.Fatalf("ledger: %+v", l)
	}
	// ledger is on disk
	if disk, err := loadLedger(e.a.P.LedgerFile()); err != nil || disk.Chain != ps[2].chain || len(disk.Pieces) != 3 {
		t.Fatalf("ledger file: %+v %v", disk, err)
	}
	// backup.now without further changes must not fail; every FLUSH came from enable/now
	if n := e.db.count("FLUSH BINARY LOGS"); n != 4 { // 1 at the epoch start + 3 backup.now
		t.Fatalf("FLUSH count %d", n)
	}
}

func TestBackupNowRefusedWhenNotActive(t *testing.T) {
	e := newBkEnv(t, nil)
	f := e.cmd("now-off", "backup.now", "")
	if f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "disabled") {
		t.Fatalf("%+v", f.Data)
	}
	e.ops.bk.setWish(true, "ep-1", 30)
	e.mustSucceed("ep-1", "backup.enable", "[]") // PHP sends [] for empty args; default interval
	if l := e.ledger(); l.IntervalMinutes != 30 {
		t.Fatalf("default interval: %d", l.IntervalMinutes)
	}
	f = e.cmd("now-nr", "backup.now", "")
	if f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "not active") {
		t.Fatalf("%+v", f.Data)
	}
	f = e.cmd("bad-int", "backup.enable", `{"interval_minutes": "soon"}`)
	if f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "interval_minutes") {
		t.Fatalf("%+v", f.Data)
	}
	if l := e.ledger(); l.Epoch != "ep-1" {
		t.Fatalf("a rejected enable must not change the epoch: %s", l.Epoch)
	}
	// clamp
	e.ops.bk.setWish(true, "ep-2", 240)
	e.mustSucceed("ep-2", "backup.enable", `{"interval_minutes": 100000}`)
	if l := e.ledger(); l.IntervalMinutes != 240 || l.Epoch != "ep-2" {
		t.Fatalf("%+v", l)
	}
}

func TestBackupApplyConfigFailureReported(t *testing.T) {
	e := newBkEnv(t, nil)
	e.db.flag("restart_fails", true)
	f := e.cmd("apply-bad", "backup.apply_config", "")
	if f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "db_restart") {
		t.Fatalf("%+v", f.Data)
	}
	st := stepsOf(e.ops.evs("apply-bad"))
	if st[len(st)-1] != (stepEv{"db_restart", "failed"}) {
		t.Fatalf("steps %v", st)
	}
}

func TestBackupNetworkOutageResumesWithoutGaps(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	e.db.insert(2)
	e.mustSucceed("now-1", "backup.now", "")
	e.waitStored(1)

	// the whole network goes away; pieces keep being made and wait in the ledger
	e.ops.bk.set(func(s *fakeBackup) { s.down = true })
	for i := 2; i <= 4; i++ {
		e.db.insert(i)
		f := e.cmd(fmt.Sprintf("now-%d", i), "backup.now", "")
		if f.Data["status"] != "failed" {
			t.Fatalf("backup.now during an outage must fail: %+v", f.Data)
		}
	}
	hb := e.waitBackup("error with waiting pieces", func(b map[string]any) bool {
		return b["state"] == "error" && b["waiting_pieces"].(float64) >= 3
	})
	if hb["last_error"] == nil || hb["last_confirmed_seq"].(float64) != 1 {
		t.Fatalf("%v", hb)
	}
	flushes := e.db.count("FLUSH BINARY LOGS")
	time.Sleep(200 * time.Millisecond) // retries with backoff must not FLUSH again
	if n := e.db.count("FLUSH BINARY LOGS"); n != flushes {
		t.Fatalf("retries flushed the binlog: %d -> %d", flushes, n)
	}
	if got := len(e.ops.bk.stored()); got != 1 {
		t.Fatalf("nothing may arrive during the outage: %d", got)
	}
	if l := e.ledger(); len(l.waiting()) != 3 || l.waiting()[0].Seq != 2 {
		t.Fatalf("ledger waiting: %+v", l.waiting())
	}

	// the network returns: the scheduler's retry sends 2..4 in order
	e.ops.bk.set(func(s *fakeBackup) { s.down = false })
	ps := e.waitStored(4)
	checkPieces(t, ps)
	hb = e.waitBackup("recovered", func(b map[string]any) bool {
		return b["state"] == "active" && b["last_confirmed_seq"].(float64) == 4 && b["waiting_pieces"].(float64) == 0
	})
	if hb["last_error"] != nil {
		t.Fatalf("%v", hb)
	}
	for i, p := range ps {
		if p.file != fmt.Sprintf("binlog.%06d", i+2) {
			t.Fatalf("piece %d is %s", p.seq, p.file)
		}
	}
	if n := e.db.count("FLUSH BINARY LOGS"); n != flushes {
		t.Fatalf("the recovery flushed again: %d -> %d", flushes, n)
	}
}

func TestBackupLedgerSurvivesAgentRestart(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	e.db.insert(2)
	e.ops.bk.set(func(s *fakeBackup) { s.down = true })
	e.cmd("now-1", "backup.now", "") // piece 1 waits
	if w := e.ledger().waiting(); len(w) != 1 {
		t.Fatalf("waiting %+v", w)
	}

	// a second agent on the same state dir picks the waiting piece up
	b := testAgent(t, e.ops.srv.URL)
	b.P = e.a.P
	b.backupInit(t.Context())
	l := b.bk.snapshot()
	if !l.Enabled || l.Epoch != "ep-1" || len(l.waiting()) != 1 || l.waiting()[0].File != "binlog.000002" || l.EpochFirstFile != "binlog.000002" {
		t.Fatalf("restored ledger: %+v", l)
	}
	e.ops.bk.set(func(s *fakeBackup) { s.down = false })
	e.waitStored(1)
}

func TestBackupAlreadyStoredRetry(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	e.db.insert(2)
	e.ops.bk.set(func(s *fakeBackup) { s.dropResponseOnce = true }) // stored, receipt lost
	e.cmd("now-1", "backup.now", "")                                // fails (no receipt); the scheduler retry gets already_stored
	ps := e.waitStored(1)
	hb := e.waitBackup("confirmed", func(b map[string]any) bool { return b["last_confirmed_seq"].(float64) == 1 })
	if len(ps) != 1 || hb["state"] != "active" {
		t.Fatalf("%v", hb)
	}
	at := e.ops.bk.attemptsFor(1)
	if len(at) < 2 || at[0].code != "response_lost" || at[len(at)-1].code != "already_stored" || at[len(at)-1].status != 200 {
		t.Fatalf("attempts: %+v", at)
	}
	checkPieces(t, ps)
	if l := e.ledger(); l.Chain != ps[0].chain || l.LastConfirmedSeq != 1 {
		t.Fatalf("ledger %+v", l)
	}
}

func TestBackupShaMismatchIsRetried(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	e.db.insert(1)
	e.ops.bk.set(func(s *fakeBackup) { s.rejectSha = 2 })
	e.cmd("now-1", "backup.now", "")
	ps := e.waitStored(1)
	checkPieces(t, ps)
	if at := e.ops.bk.attemptsFor(1); len(at) < 3 || at[0].status != 422 {
		t.Fatalf("attempts: %+v", at)
	}
}

func TestBackupServerBehindIsResent(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	for i := 1; i <= 3; i++ {
		e.db.insert(i)
		e.mustSucceed(fmt.Sprintf("now-%d", i), "backup.now", "")
	}
	checkPieces(t, e.waitStored(3))
	// the server lost pieces 2 and 3 (restored from an older backup); the head
	// the cycle reads first shows it, so 2,3,4 go out without any 409
	e.ops.bk.truncate(1)
	e.db.insert(4)
	e.mustSucceed("now-4", "backup.now", "")
	ps := e.waitStored(4)
	checkPieces(t, ps)
	for _, a := range e.ops.bk.attempts {
		if a.status == 409 {
			t.Fatalf("no 409 expected when the head is read first: %+v", e.ops.bk.attempts)
		}
	}
	hb := e.waitBackup("all confirmed", func(b map[string]any) bool {
		return b["last_confirmed_seq"].(float64) == 4 && b["state"] == "active"
	})
	if hb["waiting_pieces"].(float64) != 0 {
		t.Fatalf("%v", hb)
	}
	for i, p := range ps {
		if p.file != fmt.Sprintf("binlog.%06d", i+2) {
			t.Fatalf("seq %d has %s", p.seq, p.file)
		}
	}
}

// The server falls behind between the head and the upload: 409 unexpected_seq,
// then the agent reads the head again and resends from the server's next seq.
func TestBackupUnexpectedSeqRecovery(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	for i := 1; i <= 3; i++ {
		e.db.insert(i)
		e.mustSucceed(fmt.Sprintf("now-%d", i), "backup.now", "")
	}
	e.waitStored(3)
	e.db.insert(4)
	e.ops.bk.set(func(s *fakeBackup) { s.onPut = func(s *fakeBackup) { s.pieces = s.pieces[:1] } })
	e.mustSucceed("now-4", "backup.now", "")
	ps := e.waitStored(4)
	checkPieces(t, ps)
	var codes []string
	for _, a := range e.ops.bk.attempts {
		codes = append(codes, fmt.Sprintf("%d:%s", a.seq, a.code))
	}
	if !strings.Contains(strings.Join(codes, " "), "4:unexpected_seq 2:stored 3:stored 4:stored") {
		t.Fatalf("attempts: %v", codes)
	}
	if hb := e.waitBackup("clean", func(b map[string]any) bool { return b["last_confirmed_seq"].(float64) == 4 }); hb["state"] != "active" {
		t.Fatalf("%v", hb)
	}
}

func TestBackupServerBehindWithMissingFilesNeedsNewEpoch(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	for i := 1; i <= 3; i++ {
		e.db.insert(i)
		e.mustSucceed(fmt.Sprintf("now-%d", i), "backup.now", "")
	}
	e.waitStored(3)
	e.ops.bk.truncate(1)
	os.Remove(filepath.Join(e.db.binlogs(), "binlog.000003")) // purged locally, e.g. after 14 days
	e.db.insert(1)
	f := e.cmd("now-4", "backup.now", "")
	if f.Data["status"] != "failed" {
		t.Fatalf("%+v", f.Data)
	}
	hb := e.waitBackup("error", func(b map[string]any) bool { return b["state"] == "error" })
	msg, _ := hb["last_error"].(string)
	if !strings.Contains(msg, "pieces missing, a new epoch is needed") {
		t.Fatalf("last_error: %q", msg)
	}
	if len(e.ops.bk.stored()) != 1 {
		t.Fatal("nothing may be uploaded out of order")
	}
	// a new epoch recovers
	e.ops.bk.setWish(true, "ep-2", 30)
	e.mustSucceed("ep-2", "backup.enable", `{}`)
	e.waitBackup("active in the new epoch", func(b map[string]any) bool { return b["state"] == "active" && b["epoch"] == "ep-2" })
	e.waitFirstFile()
	e.db.insert(2)
	e.mustSucceed("now-5", "backup.now", "")
	ps := e.waitStored(1)
	if ps[0].epoch != "ep-2" || ps[0].seq != 1 {
		t.Fatalf("%+v", ps[0])
	}
	checkPieces(t, ps)
}

func TestBackupChainMismatchStopsUploads(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	e.db.insert(1)
	e.mustSucceed("now-1", "backup.now", "")
	e.waitStored(1)
	e.ops.bk.set(func(s *fakeBackup) { s.badChain = true })
	e.db.insert(1)
	f := e.cmd("now-2", "backup.now", "")
	if f.Data["status"] != "failed" {
		t.Fatalf("%+v", f.Data)
	}
	hb := e.waitBackup("chain_mismatch", func(b map[string]any) bool { return b["state"] == "chain_mismatch" })
	if msg, _ := hb["last_error"].(string); !strings.Contains(msg, "chain") {
		t.Fatalf("%v", hb)
	}
	if hb["last_confirmed_seq"].(float64) != 1 {
		t.Fatalf("the mismatching piece must not be confirmed: %v", hb)
	}
	uploads := len(e.ops.bk.attempts)
	e.db.insert(1)
	f = e.cmd("now-3", "backup.now", "")
	if f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "chain_mismatch") {
		t.Fatalf("%+v", f.Data)
	}
	time.Sleep(300 * time.Millisecond)
	if n := len(e.ops.bk.attempts); n != uploads {
		t.Fatalf("uploads continued after the mismatch: %d -> %d", uploads, n)
	}
	// halt survives an agent restart
	if disk, _ := loadLedger(e.a.P.LedgerFile()); disk.Halted != haltChainMismatch {
		t.Fatalf("halt not persisted: %+v", disk)
	}
	// only a new epoch lifts it
	e.ops.bk.set(func(s *fakeBackup) { s.badChain = false })
	e.ops.bk.setWish(true, "ep-2", 30)
	e.mustSucceed("ep-2", "backup.enable", `{"interval_minutes": 30}`)
	e.waitBackup("active again", func(b map[string]any) bool { return b["state"] == "active" && b["epoch"] == "ep-2" })
	e.waitFirstFile()
	e.db.insert(1)
	e.mustSucceed("now-4", "backup.now", "")
	ps := e.waitStored(1)
	checkPieces(t, ps)
	if ps[0].epoch != "ep-2" {
		t.Fatalf("%+v", ps[0])
	}
}

func TestBackupDisableStopsAndServerWishWins(t *testing.T) {
	e := newBkEnv(t, func(a *Agent) { a.IntervalOverride = 150 * time.Millisecond })
	e.enableAndActivate("ep-1", 30)
	e.waitStored(1) // scheduled cycles produce pieces on their own
	e.ops.bk.setWish(false, "ep-1", 30)
	e.mustSucceed("dis-1", "backup.disable", "")
	e.waitBackup("off", func(b map[string]any) bool { return b["state"] == "off" && b["enabled"] == false })
	time.Sleep(100 * time.Millisecond)
	flushes, stored := e.db.count("FLUSH BINARY LOGS"), len(e.ops.bk.stored())
	time.Sleep(500 * time.Millisecond)
	if e.db.count("FLUSH BINARY LOGS") != flushes || len(e.ops.bk.stored()) != stored {
		t.Fatal("a disabled backup must not flush or upload")
	}
	f := e.cmd("now-off", "backup.now", "")
	if f.Data["status"] != "failed" {
		t.Fatalf("%+v", f.Data)
	}
	// MariaDB settings are untouched by disable
	if _, err := os.Stat(filepath.Join(e.db.mycnf(), "turbo-backup.cnf")); err != nil {
		t.Fatal("disable must not remove the settings file")
	}

	// the backup.enable command was lost; the head says enabled with a new epoch -> the agent follows
	e.ops.bk.setWish(true, "ep-lost", 15)
	e.waitBackup("follows the server", func(b map[string]any) bool {
		return b["state"] == "active" && b["epoch"] == "ep-lost" && b["interval_minutes"].(float64) == 15
	})
	deadline := time.Now().Add(5 * time.Second)
	for e.ledger().EpochFirstFile == "" { // the adopted epoch starts with its own FLUSH
		if time.Now().After(deadline) {
			t.Fatalf("%+v", e.ledger())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// ... and when the server wants it off, the agent disables itself without a command
	e.ops.bk.setWish(false, "ep-lost", 15)
	e.waitBackup("server disabled it", func(b map[string]any) bool { return b["state"] == "off" })
}

func TestBackupWrongEpochFollowsServer(t *testing.T) {
	e := newBkEnv(t, func(a *Agent) { a.IntervalOverride = time.Hour })
	e.enableAndActivate("ep-1", 30)
	e.db.insert(1)
	e.mustSucceed("now-1", "backup.now", "")
	e.waitStored(1)
	// the operator re-enabled backup on the server (new epoch) and the command did not arrive yet
	e.ops.bk.setWish(true, "ep-9", 30)
	e.db.insert(1)
	e.cmd("now-2", "backup.now", "") // head -> adopts ep-9 -> aborts; the next cycle starts it
	e.waitBackup("ep-9 active", func(b map[string]any) bool { return b["state"] == "active" && b["epoch"] == "ep-9" })
	e.waitFirstFile()
	e.db.insert(2)
	e.mustSucceed("now-3", "backup.now", "")
	ps := e.waitStored(1)
	checkPieces(t, ps)
	if ps[0].epoch != "ep-9" {
		t.Fatalf("%+v", ps[0])
	}
	// the (late) command with the same id as the adopted epoch must not start yet another epoch
	e.mustSucceed("ep-9", "backup.enable", `{"interval_minutes": 20}`)
	l := e.ledger()
	if l.Epoch != "ep-9" || l.IntervalMinutes != 20 || l.LastConfirmedSeq != 1 || len(l.Pieces) != 1 {
		t.Fatalf("idempotent enable broke the ledger: %+v", l)
	}
}

func TestBackupHeartbeatShowsUploadProgress(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	e.db.insert(50)
	hold := make(chan struct{})
	e.ops.bk.set(func(s *fakeBackup) { s.hold = hold })
	e.ops.enqueue(e.ops.cmd("now-1", "backup.now", time.Now().Add(time.Minute)))
	hb := e.waitBackup("an upload in flight", func(b map[string]any) bool { return b["current_upload"] != nil })
	cu := hb["current_upload"].(map[string]any)
	if cu["seq"].(float64) != 1 {
		t.Fatalf("%v", cu)
	}
	for _, k := range []string{"percent", "kbps"} {
		if _, ok := cu[k]; !ok {
			t.Fatalf("current_upload lacks %s: %v", k, cu)
		}
	}
	// while uploading the fast heartbeat is used (BusyHeartbeatOverride 30 ms vs 100 ms idle)
	e.ops.mu.Lock()
	n0 := len(e.ops.hbs)
	e.ops.mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	e.ops.mu.Lock()
	n1 := len(e.ops.hbs)
	e.ops.mu.Unlock()
	if n1-n0 < 5 {
		t.Fatalf("only %d heartbeats in 300 ms while uploading", n1-n0)
	}
	close(hold)
	e.ops.waitFinished(t, "now-1")
	e.waitBackup("upload finished", func(b map[string]any) bool {
		return b["current_upload"] == nil && b["last_confirmed_seq"].(float64) == 1
	})
}

func TestBackupDeployRunsBackupAndDBConfigSteps(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	e.db.insert(3)
	e.mustSucceed("dep-1", "deploy", "")
	got := fmt.Sprint(stepsOf(e.ops.evs("dep-1")))
	want := fmt.Sprint([]stepEv{
		{"backup", "started"}, {"backup", "done"},
		{"maintenance_on", "started"}, {"maintenance_on", "done"},
		{"pull", "started"}, {"pull", "done"},
		{"deploy_sh", "started"},
		{"composer", "started"}, {"composer", "done"},
		{"migrate", "started"}, {"migrate", "done"},
		{"deploy_sh", "done"},
		{"db_config", "skipped"}, // binary log already active
		{"maintenance_off", "started"}, {"maintenance_off", "done"},
		{"health", "started"}, {"health", "done"},
	})
	if got != want {
		t.Fatalf("steps:\n got %s\nwant %s", got, want)
	}
	ps := e.ops.bk.stored()
	if len(ps) != 1 || ps[0].file != "binlog.000002" {
		t.Fatalf("the deploy's backup step must upload what was written before the update: %+v", ps)
	}
	checkPieces(t, ps)
	if !strings.Contains(strings.Join(logsOf(e.ops.evs("dep-1")), "\n"), "all pieces confirmed") {
		t.Error("missing backup note in the log")
	}
}

func TestBackupDeployActivatesBinlogInDBConfigStep(t *testing.T) {
	e := newBkEnv(t, nil)
	e.ops.bk.setWish(true, "ep-1", 30)
	e.mustSucceed("ep-1", "backup.enable", `{}`) // binary log is off -> needs_restart
	e.mustSucceed("dep-1", "deploy", "")
	got := fmt.Sprint(stepsOf(e.ops.evs("dep-1")))
	if !strings.Contains(got, "{backup skipped} {maintenance_on") || !strings.Contains(got, "{deploy_sh done} {db_config started} {db_config done} {maintenance_off started}") {
		t.Fatalf("steps: %s", got)
	}
	if e.db.count("rc-service mariadb restart") != 1 {
		t.Fatalf("restart count %d", e.db.count("rc-service mariadb restart"))
	}
	e.waitBackup("active", func(b map[string]any) bool { return b["state"] == "active" })
	if l := e.ledger(); l.EpochFirstFile != "binlog.000002" {
		t.Fatalf("epoch_first_file after the deploy's restart: %q", l.EpochFirstFile)
	}
	// next deploy: active -> backup runs, db_config skipped
	e.db.insert(2)
	e.mustSucceed("dep-2", "deploy", "")
	got = fmt.Sprint(stepsOf(e.ops.evs("dep-2")))
	if !strings.HasPrefix(got, "[{backup started} {backup done}") || !strings.Contains(got, "{db_config skipped}") {
		t.Fatalf("steps: %s", got)
	}
	if e.db.count("rc-service mariadb restart") != 1 {
		t.Fatal("MariaDB must not be restarted again")
	}
	e.waitStored(1)
}

func TestBackupDeployFailedBackupDoesNotFailDeploy(t *testing.T) {
	e := newBkEnv(t, func(a *Agent) { a.BackupStepTimeout = 400 * time.Millisecond })
	e.enableAndActivate("ep-1", 30)
	e.db.insert(1)
	e.ops.bk.set(func(s *fakeBackup) { s.down = true })
	f := e.mustSucceed("dep-1", "deploy", "")
	steps := stepsOf(e.ops.evs("dep-1"))
	if steps[0] != (stepEv{"backup", "started"}) || steps[1] != (stepEv{"backup", "failed"}) {
		t.Fatalf("steps %v", steps)
	}
	if msg := f.Data["message"].(string); !strings.Contains(msg, "backup step failed") {
		t.Fatalf("finished.message: %q", msg)
	}
	if steps[len(steps)-1] != (stepEv{"health", "done"}) {
		t.Fatalf("the update must go on: %v", steps)
	}
}

// A cycle that is stuck uploading must neither run beside the deploy's backup
// step nor stop the deploy: the step waits for the lock (bounded) and fails.
func TestBackupDeployWaitsForRunningCycleThenGoesOn(t *testing.T) {
	e := newBkEnv(t, func(a *Agent) {
		a.IntervalOverride = 100 * time.Millisecond
		a.BackupStepTimeout = 500 * time.Millisecond
		a.UploadTimeout = 20 * time.Second
	})
	e.enableAndActivate("ep-1", 30)
	hold := make(chan struct{})
	e.ops.bk.set(func(s *fakeBackup) { s.hold = hold })
	e.waitBackup("a scheduled upload is stuck", func(b map[string]any) bool { return b["current_upload"] != nil })
	start := time.Now()
	f := e.mustSucceed("dep-1", "deploy", "")
	if time.Since(start) < 400*time.Millisecond {
		t.Fatalf("the backup step should have waited for the lock (%s)", time.Since(start))
	}
	steps := stepsOf(e.ops.evs("dep-1"))
	if steps[0] != (stepEv{"backup", "started"}) || steps[1] != (stepEv{"backup", "failed"}) {
		t.Fatalf("steps %v", steps)
	}
	if !strings.Contains(f.Data["message"].(string), "still running") {
		t.Fatalf("message: %v", f.Data["message"])
	}
	close(hold)
	e.waitStored(1)
}

func TestBackupPurgesOnlyConfirmedOldFiles(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	for i := 1; i <= 3; i++ {
		e.db.insert(1)
		e.mustSucceed(fmt.Sprintf("now-%d", i), "backup.now", "")
	}
	e.waitStored(3)
	if strings.Contains(e.db.calls(), "PURGE") {
		t.Fatal("nothing is older than 7 days yet")
	}
	// age the files: 000001 (pre-epoch, never confirmed), 000002 and 000003 (confirmed), 000004 waiting-free
	old := time.Now().Add(-9 * 24 * time.Hour)
	for _, n := range []string{"binlog.000001", "binlog.000002", "binlog.000003"} {
		os.Chtimes(filepath.Join(e.db.binlogs(), n), old, old)
	}
	e.db.insert(1)
	e.mustSucceed("now-4", "backup.now", "")
	if strings.Contains(e.db.calls(), "PURGE") {
		t.Fatal("the unconfirmed pre-epoch file must block the purge")
	}
	os.Remove(filepath.Join(e.db.binlogs(), "binlog.000001")) // the 14 day safety net removed it
	e.db.insert(1)
	e.mustSucceed("now-5", "backup.now", "")
	if !strings.Contains(e.db.calls(), "PURGE BINARY LOGS TO 'binlog.000004'") {
		t.Fatalf("calls:\n%s", e.db.calls())
	}
	if _, err := os.Stat(filepath.Join(e.db.binlogs(), "binlog.000002")); err == nil {
		t.Fatal("confirmed old file should be purged")
	}
	if _, err := os.Stat(filepath.Join(e.db.binlogs(), "binlog.000004")); err != nil {
		t.Fatal("recent files must stay")
	}
}

func TestBackupUnconfirmedOldFileWarnsInHeartbeat(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	e.db.insert(1)
	old := time.Now().Add(-11 * 24 * time.Hour)
	os.Chtimes(filepath.Join(e.db.binlogs(), "binlog.000002"), old, old)
	e.ops.bk.set(func(s *fakeBackup) { s.down = true })
	e.cmd("now-1", "backup.now", "") // piece 1 waits
	e.cmd("now-2", "backup.now", "")
	hb := e.waitBackup("warning", func(b map[string]any) bool {
		m, _ := b["last_error"].(string)
		return strings.Contains(m, "10 days")
	})
	if hb["oldest_waiting_minutes"].(float64) < 10*24*60 {
		t.Fatalf("oldest_waiting_minutes %v", hb["oldest_waiting_minutes"])
	}
}

func TestBackupFollowsServerAtStart(t *testing.T) {
	e := newBkEnv(t, nil)
	// server wish set before anything: the agent starts disabled and adopts it from the head
	e.ops.bk.setWish(true, "ep-start", 20)
	e.db.flag("restart_fails", false)
	e.waitBackup("follows at start", func(b map[string]any) bool { return b["epoch"] == "ep-start" && b["interval_minutes"].(float64) == 20 })
	// binary log still off
	e.waitBackup("needs_restart", func(b map[string]any) bool { return b["state"] == "needs_restart" })
}

func TestBackupUploadReenrollsOn401(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	e.db.insert(1)
	e.ops.mu.Lock()
	before := e.ops.enrolls
	e.ops.curKey = "revoked-elsewhere"
	e.ops.mu.Unlock()
	e.mustSucceed("now-1", "backup.now", "")
	checkPieces(t, e.waitStored(1))
	e.ops.mu.Lock()
	defer e.ops.mu.Unlock()
	if e.ops.enrolls <= before {
		t.Fatalf("no re-enrollment after the 401 (%d -> %d)", before, e.ops.enrolls)
	}
}

func TestBackupSeqConflictIsAnErrorNotAGap(t *testing.T) {
	e := newBkEnv(t, nil)
	e.enableAndActivate("ep-1", 30)
	e.db.insert(1)
	// the server ends up with a different piece 1 right before the upload
	e.ops.bk.set(func(s *fakeBackup) {
		s.onPut = func(s *fakeBackup) { s.pieces = []srvPiece{{seq: 1, sha: "deadbeef", chain: "x", to: "[0-1-1]"}} }
	})
	f := e.cmd("now-1", "backup.now", "")
	if f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "seq_conflict") {
		t.Fatalf("%+v", f.Data)
	}
	hb := e.waitBackup("error", func(b map[string]any) bool { return b["state"] == "error" })
	if hb["last_confirmed_seq"].(float64) != 0 || hb["waiting_pieces"].(float64) != 1 {
		t.Fatalf("%v", hb)
	}
}
