package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseGtidList(t *testing.T) {
	real := []string{
		"binlog.000002\t4\tFormat_desc\t1\t256\tServer ver: 11.4.5-MariaDB-log, Binlog ver: 4",
		"binlog.000002\t256\tGtid_list\t1\t299\t[0-1-88213]",
		"binlog.000002\t299\tBinlog_checkpoint\t1\t339\tbinlog.000001",
	}
	cases := []struct {
		name  string
		lines []string
		want  string
		fail  bool
	}{
		{"single", real, "[0-1-88213]", false},
		{"empty", []string{"b.000001\t4\tFormat_desc\t1\t256\tServer ver [x]", "b.000001\t256\tGtid_list\t1\t285\t[]"}, "[]", false},
		{"two domains", []string{"b.000009\t256\tGtid_list\t1\t310\t[0-1-5,1-2-9]"}, "[0-1-5,1-2-9]", false},
		{"spaces inside", []string{"b.000009\t256\tGtid_list\t1\t310\t[0-1-5, 1-2-9]"}, "[0-1-5,1-2-9]", false},
		{"spaces not tabs", []string{"binlog.000002   256  Gtid_list  1  299  [0-1-3]"}, "[0-1-3]", false},
		{"spaces empty", []string{"binlog.000002   256  Gtid_list  1  285  []"}, "[]", false},
		{"no brackets", []string{"b.000001\t256\tGtid_list\t1\t299\t0-1-88213"}, "[0-1-88213]", false},
		{"no brackets two", []string{"b.000001\t256\tGtid_list\t1\t299\t0-1-5, 1-2-9"}, "[0-1-5,1-2-9]", false},
		{"no brackets empty", []string{"b.000001\t256\tGtid_list\t1\t285\t"}, "[]", false},
		{"lowercase type", []string{"b.000001\t256\tgtid_list\t1\t299\t[0-1-7]"}, "[0-1-7]", false},
		{"bracket in other event first", []string{"b.000001\t4\tFormat_desc\t1\t256\tServer ver: [weird]", "b.000001\t256\tGtid_list\t1\t299\t[0-1-7]"}, "[0-1-7]", false},
		{"missing", []string{"b.000001\t4\tFormat_desc\t1\t256\tx", "b.000001\t256\tGtid\t1\t299\tGTID 0-1-1"}, "", true},
		{"garbage", []string{"b.000001\t256\tGtid_list\t1\t299\tnonsense"}, "", true},
		{"none", nil, "", true},
	}
	for _, c := range cases {
		got, err := parseGtidList(c.lines)
		if (err != nil) != c.fail || got != c.want {
			t.Errorf("%s: got %q err=%v, want %q fail=%v", c.name, got, err, c.want, c.fail)
		}
	}
}

func TestParseBinaryLogs(t *testing.T) {
	got := parseBinaryLogs([]string{"binlog.000001\t893", "binlog.000002\t379\tNo", "", "binlog.000003"})
	if len(got) != 3 || got[0].Name != "binlog.000001" || got[0].Size != 893 || got[1].Size != 379 || got[2].Size != 0 {
		t.Fatalf("%+v", got)
	}
}

// The vector was produced with PHP: hash('sha256', $prev.$sha).
func TestChainVector(t *testing.T) {
	a := "ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb"
	b := "3e23e8160039594a33894f6564e1b1348bbd7a0088d42c4acb73eeaed59c009d"
	c1 := chainNext("", a)
	c2 := chainNext(c1, b)
	if c1 != "da3811154d59c4267077ddd8bb768fa9b06399c486e1fc00485116b57c9872f5" ||
		c2 != "5b00b81ffc344f03faa2ceb3bbe2532b158352d306c8dc594247d89b6fd1fbf3" {
		t.Fatalf("chain vector: %s %s", c1, c2)
	}
}

func TestChainEqualsPHP(t *testing.T) {
	php, err := exec.LookPath("php")
	if err != nil {
		t.Skip("php not installed")
	}
	prev, sha := chainNext("", "aa"), "bb12"
	out, err := exec.Command(php, "-r", `echo hash('sha256', $argv[1].$argv[2]);`, "--", prev, sha).Output()
	if err != nil {
		t.Skipf("php failed: %v", err)
	}
	if string(out) != chainNext(prev, sha) {
		t.Fatalf("php %s != go %s", out, chainNext(prev, sha))
	}
}

func TestLedgerPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "backup-ledger.json")
	l, err := loadLedger(path)
	if err != nil || l.Enabled || l.IntervalMinutes != 30 || len(l.Pieces) != 0 {
		t.Fatalf("fresh ledger: %+v %v", l, err)
	}
	l.startEpoch("ep-1", 10)
	l.EpochFirstFile = "binlog.000002"
	l.Pieces = []Piece{
		{Seq: 1, File: "binlog.000002", GtidFrom: "[0-1-1]", GtidTo: "[0-1-5]", Sha256: "aa", Chain: "cc", Confirmed: true},
		{Seq: 2, File: "binlog.000003", GtidFrom: "[0-1-5]", GtidTo: "[0-1-9]"},
	}
	l.LastConfirmedSeq, l.Chain = 1, "cc"
	if err := saveLedger(path, l); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	ents, _ := os.ReadDir(filepath.Dir(path))
	if len(ents) != 1 {
		t.Fatalf("temp files left behind: %v", ents)
	}
	back, err := loadLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	x, _ := json.Marshal(l)
	y, _ := json.Marshal(back)
	if string(x) != string(y) {
		t.Fatalf("round trip differs:\n%s\n%s", x, y)
	}
	if w := back.waiting(); len(w) != 1 || w[0].Seq != 2 {
		t.Fatalf("waiting %+v", w)
	}
	// corrupt file is moved aside, never overwritten
	os.WriteFile(path, []byte("{not json"), 0o600)
	b := newBackupState()
	corrupt, err := b.load(path)
	if err != nil || corrupt == "" {
		t.Fatalf("corrupt=%q err=%v", corrupt, err)
	}
	if _, err := os.Stat(corrupt); err != nil {
		t.Fatal("corrupt file not kept")
	}
	if b.snapshot().Enabled {
		t.Fatal("must start empty")
	}
}

func TestEpochHandling(t *testing.T) {
	l := &Ledger{IntervalMinutes: 30}
	l.startEpoch("ep-1", 1) // clamped up to 5
	if !l.Enabled || l.Epoch != "ep-1" || l.IntervalMinutes != 5 || l.EpochFirstFile != "" {
		t.Fatalf("%+v", l)
	}
	l.EpochFirstFile = "binlog.000002"
	l.Pieces = []Piece{{Seq: 1, File: "binlog.000002", Confirmed: true, Chain: "c"}, {Seq: 2, File: "binlog.000003"}}
	l.Chain, l.LastConfirmedSeq, l.LastConfirmedAt, l.LastGtidTo = "c", 1, "t", "[0-1-9]"
	l.Halted = haltChainMismatch
	l.startEpoch("ep-2", 999) // clamped down to 240
	if l.Epoch != "ep-2" || l.IntervalMinutes != 240 || l.Halted != "" || len(l.Pieces) != 0 ||
		l.Chain != "" || l.LastConfirmedSeq != 0 || l.EpochFirstFile != "" || l.LastGtidTo != "" {
		t.Fatalf("new epoch must reset: %+v", l)
	}
	if len(l.PastConfirmed) != 1 || l.PastConfirmed[0] != "binlog.000002" {
		t.Fatalf("confirmed files of the old epoch must be kept for purging: %v", l.PastConfirmed)
	}
	if !l.confirmedFiles()["binlog.000002"] || l.confirmedFiles()["binlog.000003"] {
		t.Fatal("confirmedFiles wrong")
	}
}

func TestIntervalClampAndArgs(t *testing.T) {
	for in, want := range map[int]int{-3: 30, 0: 30, 1: 5, 4: 5, 5: 5, 30: 30, 240: 240, 241: 240, 100000: 240} {
		if got := clampInterval(in); got != want {
			t.Errorf("clampInterval(%d) = %d, want %d", in, got, want)
		}
	}
	cases := []struct {
		args string
		want int
		bad  bool
	}{
		{`{}`, 30, false}, {`[]`, 30, false}, {`null`, 30, false}, {``, 30, false},
		{`{"interval_minutes": 45}`, 45, false},
		{`{"interval_minutes": 2}`, 5, false},
		{`{"interval_minutes": 9999}`, 240, false},
		{`{"interval_minutes": 12.9}`, 12, false},
		{`{"interval_minutes": "15"}`, 15, false},
		{`{"interval_minutes": null}`, 30, false},
		{`{"interval_minutes": 20, "unknown": {"x": 1}}`, 20, false},
		{`{"interval_minutes": "abc"}`, 0, true},
		{`{"interval_minutes": true}`, 0, true},
		{`"text"`, 0, true},
	}
	for _, c := range cases {
		m, err := parseBackupArgs(json.RawMessage(c.args))
		if err != nil {
			if !c.bad {
				t.Errorf("%s: args error %v", c.args, err)
			}
			continue
		}
		got, err := intervalArg(m)
		if (err != nil) != c.bad || (!c.bad && got != c.want) {
			t.Errorf("%s: got %d err=%v want %d bad=%v", c.args, got, err, c.want, c.bad)
		}
	}
}

func TestMyCnfContent(t *testing.T) {
	want := "[mariadb]\n" +
		"server_id = 1\n" +
		"log_bin = /var/lib/mysql/binlog\n" +
		"binlog_format = ROW\n" +
		"sync_binlog = 1\n" +
		"binlog_do_db = turbo_db\n" +
		"max_binlog_size = 64M\n" +
		"binlog_expire_logs_seconds = 1209600\n"
	if got := myCnfContent("turbo_db", "/var/lib/mysql"); got != want {
		t.Fatalf("got:\n%s", got)
	}
	if got := myCnfContent("shop_2", "/data/db/"); !strings.Contains(got, "binlog_do_db = shop_2\n") || !strings.Contains(got, "log_bin = /data/db/binlog\n") {
		t.Fatalf("got:\n%s", got)
	}
}

func TestSelectPurge(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	mk := func(name string, age time.Duration) binlogFile { return binlogFile{Name: name, MTime: now.Add(-age)} }
	conf := map[string]bool{"b.000002": true, "b.000003": true, "b.000004": true}
	files := []binlogFile{mk("b.000001", 20*day), mk("b.000002", 9*day), mk("b.000003", 8*day), mk("b.000004", 2*day), mk("b.000005", time.Hour)}
	// b.000001 was never confirmed (before the epoch): it blocks everything
	if got := selectPurge(files, conf, now); got != "" {
		t.Fatalf("unconfirmed first file must block: %q", got)
	}
	conf["b.000001"] = true
	if got := selectPurge(files, conf, now); got != "b.000004" {
		t.Fatalf("purge to %q, want b.000004 (000001..000003 are confirmed and older than 7 days)", got)
	}
	// a young confirmed file stops the run; the open file is never purged
	conf["b.000005"] = true
	files[4].MTime = now.Add(-30 * day)
	files[3].MTime = now.Add(-30 * day)
	if got := selectPurge(files, conf, now); got != "b.000005" {
		t.Fatalf("the last file must never be purged: got %q", got)
	}
	// unconfirmed in the middle
	delete(conf, "b.000003")
	if got := selectPurge(files, conf, now); got != "b.000003" {
		t.Fatalf("got %q, want purge up to (not including) the unconfirmed b.000003", got)
	}
	// exactly 7 days is not "older than 7 days"
	f2 := []binlogFile{{Name: "b.000001", MTime: now.Add(-7 * day)}, {Name: "b.000002", MTime: now}}
	if got := selectPurge(f2, map[string]bool{"b.000001": true}, now); got != "" {
		t.Fatalf("7 days exactly: %q", got)
	}
	if got := selectPurge(nil, nil, now); got != "" {
		t.Fatal(got)
	}
}

func TestUnconfirmedOld(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	l := &Ledger{Enabled: true, EpochFirstFile: "b.000003", Pieces: []Piece{{Seq: 1, File: "b.000003", Confirmed: true}}}
	files := []binlogFile{
		{Name: "b.000001", MTime: now.Add(-12 * day)}, // before the epoch: ignored
		{Name: "b.000003", MTime: now.Add(-12 * day)}, // confirmed
		{Name: "b.000004", MTime: now.Add(-11 * day)}, // old and unconfirmed
		{Name: "b.000005", MTime: now.Add(-3 * day)},  // young
		{Name: "b.000006", MTime: now.Add(-20 * day)}, // the open file: ignored
	}
	if n := unconfirmedOld(files, l, now); n != 1 {
		t.Fatalf("got %d", n)
	}
	l.Enabled = false
	if n := unconfirmedOld(files, l, now); n != 0 {
		t.Fatalf("disabled: %d", n)
	}
}

func TestLedgerTrimKeepsWaitingAndLast(t *testing.T) {
	l := &Ledger{Enabled: true}
	for i := 1; i <= maxLedgerPieces+10; i++ {
		l.Pieces = append(l.Pieces, Piece{Seq: i, File: "f", Confirmed: i < maxLedgerPieces+5})
	}
	l.trim()
	if len(l.Pieces) > maxLedgerPieces || l.piece(maxLedgerPieces+10) == nil || l.piece(maxLedgerPieces+6) == nil {
		t.Fatalf("trim lost pieces: %d", len(l.Pieces))
	}
	if len(l.waiting()) != 6 {
		t.Fatalf("waiting pieces must survive: %d", len(l.waiting()))
	}
}
