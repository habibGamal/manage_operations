package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseDumpHeader(t *testing.T) {
	lines := []string{
		"-- MariaDB dump 10.19  Distrib 11.4.5-MariaDB, for Linux (x86_64)",
		"--",
		"-- Position to start replication or point-in-time recovery from",
		"--",
		"-- CHANGE MASTER TO MASTER_LOG_FILE='binlog.000321', MASTER_LOG_POS=389;",
		"-- SET GLOBAL gtid_slave_pos='0-1-88301';",
	}
	h, err := parseDumpHeader(lines, "")
	if err != nil || h.BinlogFile != "binlog.000321" || h.BinlogPos != 389 || h.GtidPos != "[0-1-88301]" {
		t.Fatalf("%+v %v", h, err)
	}
	// empty list, several domains
	h, err = parseDumpHeader([]string{"-- CHANGE MASTER TO MASTER_LOG_FILE='binlog.000001', MASTER_LOG_POS=4;", "-- SET GLOBAL gtid_slave_pos='';"}, "")
	if err != nil || h.GtidPos != "[]" || h.BinlogPos != 4 {
		t.Fatalf("%+v %v", h, err)
	}
	h, err = parseDumpHeader([]string{"-- CHANGE MASTER TO MASTER_LOG_FILE='binlog.000001', MASTER_LOG_POS=4;", "-- SET GLOBAL gtid_slave_pos='0-1-5,1-2-7';"}, "")
	if err != nil || h.GtidPos != "[0-1-5,1-2-7]" {
		t.Fatalf("%+v %v", h, err)
	}
	// errors: a missing line, an odd file name, and a line past the first 60
	for name, in := range map[string][]string{
		"no change master": {"-- SET GLOBAL gtid_slave_pos='0-1-1';"},
		"no gtid":          {"-- CHANGE MASTER TO MASTER_LOG_FILE='binlog.000001', MASTER_LOG_POS=4;"},
		"bad file":         {"-- CHANGE MASTER TO MASTER_LOG_FILE='../etc/passwd', MASTER_LOG_POS=4;", "-- SET GLOBAL gtid_slave_pos='';"},
		"empty":            nil,
	} {
		if _, err := parseDumpHeader(in, ""); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// a real dump prints gtid_slave_pos after the data: the stream scan hands it in
	h, err = parseDumpHeader([]string{"-- CHANGE MASTER TO MASTER_LOG_FILE='binlog.000009', MASTER_LOG_POS=325;"}, "-- SET GLOBAL gtid_slave_pos='0-1-77';")
	if err != nil || h.GtidPos != "[0-1-77]" || h.BinlogFile != "binlog.000009" {
		t.Fatalf("%+v %v", h, err)
	}
	if _, err := parseDumpHeader(nil, "-- SET GLOBAL gtid_slave_pos='0-1-77';"); err == nil {
		t.Error("CHANGE MASTER must be in the first 60 lines")
	}
	late := make([]string, 60)
	late = append(late, "-- CHANGE MASTER TO MASTER_LOG_FILE='binlog.000001', MASTER_LOG_POS=4;", "-- SET GLOBAL gtid_slave_pos='';")
	if _, err := parseDumpHeader(late, ""); err == nil {
		t.Error("lines after the first 60 must not count")
	}
}

func TestHeadSinkKeepsFirstLinesAndCountsBytes(t *testing.T) {
	var out strings.Builder
	s := &headSink{w: &out}
	data := ""
	for i := 0; i < 100; i++ {
		data += fmt.Sprintf("line %d\n", i)
	}
	// written in awkward pieces
	for i := 0; i < len(data); i += 7 {
		j := i + 7
		if j > len(data) {
			j = len(data)
		}
		s.Write([]byte(data[i:j]))
	}
	if out.String() != data || s.raw != int64(len(data)) {
		t.Fatal("data must pass through unchanged")
	}
	if len(s.lines) != dumpHeaderLines || s.lines[0] != "line 0" || s.lines[59] != "line 59" || !s.done {
		t.Fatalf("lines: %d %q", len(s.lines), s.lines[len(s.lines)-1])
	}
	// the gtid line is found anywhere, also split over writes and as the last line
	var out2 strings.Builder
	s2 := &headSink{w: &out2}
	body := strings.Repeat("INSERT INTO t VALUES (1);\n", 500) + "-- SET GLOBAL gtid_slave_pos='0-1-88301';"
	for i := 0; i < len(body); i += 13 {
		j := i + 13
		if j > len(body) {
			j = len(body)
		}
		s2.Write([]byte(body[i:j]))
	}
	s2.line(s2.part)
	if s2.gtid != "-- SET GLOBAL gtid_slave_pos='0-1-88301';" {
		t.Fatalf("gtid line: %q", s2.gtid)
	}
}

func TestChunkMath(t *testing.T) {
	const cs = int64(8 << 20)
	cases := []struct {
		size int64
		n    int
	}{{0, 0}, {1, 1}, {cs - 1, 1}, {cs, 1}, {cs + 1, 2}, {10 * cs, 10}, {10*cs + 5, 11}}
	for _, c := range cases {
		if got := chunkCount(c.size, cs); got != c.n {
			t.Errorf("chunkCount(%d) = %d, want %d", c.size, got, c.n)
		}
	}
	size := 2*cs + 123
	var total int64
	for n := 0; n < chunkCount(size, cs); n++ {
		off, l := chunkBounds(n, size, cs)
		if off != int64(n)*cs {
			t.Fatalf("offset %d: %d", n, off)
		}
		if n < 2 && l != cs {
			t.Fatalf("chunk %d must be exactly the chunk size, got %d", n, l)
		}
		total += l
	}
	if _, l := chunkBounds(3, size, cs); l != 0 {
		t.Fatal("out of range chunk")
	}
	if total != size {
		t.Fatalf("chunks add up to %d, want %d", total, size)
	}
	if cs != 8388608 {
		t.Fatal("chunk size is 8 MiB")
	}
}

func TestNextFullTimeAndPlanFull(t *testing.T) {
	loc := time.FixedZone("EET", 2*3600)
	made := time.Date(2026, 12, 10, 1, 0, 3, 0, loc) // a Thursday, 01:00 local
	// 7 days later is Dec 17 01:00 -> before full_hour 3 -> due at 03:00 of that day
	if got := nextFullTime(made, 7, 3, loc); !got.Equal(time.Date(2026, 12, 17, 3, 0, 0, 0, loc)) {
		t.Fatalf("got %v", got)
	}
	// made at 04:30 -> 7 days later 04:30 is already past full_hour -> due right then
	made2 := time.Date(2026, 12, 10, 4, 30, 0, 0, loc)
	if got := nextFullTime(made2, 7, 3, loc); !got.Equal(time.Date(2026, 12, 17, 4, 30, 0, 0, loc)) {
		t.Fatalf("got %v", got)
	}

	l := newLedger()
	l.Enabled, l.Epoch, l.EpochFirstFile = true, "ep", "binlog.000002"
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, loc)

	// no copy yet in this epoch: both kinds at once (first full right after activation)
	if k, resume := planFull(l, now, loc, true); fmt.Sprint(k) != "[db files]" || resume {
		t.Fatalf("%v %v", k, resume)
	}
	// not active / disabled / halted / held / no first file: nothing
	if k, _ := planFull(l, now, loc, false); k != nil {
		t.Fatal("must wait for active")
	}
	for name, mut := range map[string]func(l *Ledger){
		"disabled": func(l *Ledger) { l.Enabled = false }, "halted": func(l *Ledger) { l.Halted = "chain_mismatch" },
		"hold": func(l *Ledger) { l.HoldEpoch = "ep" }, "nofirst": func(l *Ledger) { l.EpochFirstFile = "" },
	} {
		c := l.clone()
		mut(c)
		if k, _ := planFull(c, now, loc, true); k != nil {
			t.Errorf("%s: %v", name, k)
		}
	}

	// a completed copy of an older epoch does not count
	l.addFull(FullDone{Kind: kindDB, ID: "old", Epoch: "other", MadeAt: now.Add(-time.Hour).Format(time.RFC3339)})
	if k, _ := planFull(l, now, loc, true); fmt.Sprint(k) != "[db files]" {
		t.Fatalf("%v", k)
	}
	// fresh copy: nothing due, and next_full_at is in the future
	l.addFull(FullDone{Kind: kindDB, ID: "a", Epoch: "ep", MadeAt: now.Add(-time.Hour).Format(time.RFC3339)})
	if k, _ := planFull(l, now, loc, true); k != nil {
		t.Fatalf("%v", k)
	}
	if nx := nextFullAt(l, now, loc); !nx.After(now) {
		t.Fatalf("next_full_at %v", nx)
	}
	// an unfinished files copy from an earlier job is continued first
	l.FilesPending = true
	if k, _ := planFull(l, now, loc, true); fmt.Sprint(k) != "[files]" {
		t.Fatalf("%v", k)
	}
	l.FilesPending = false
	// 8 days old: due when the clock is at/after full_hour, not before
	l.Fulls = nil
	l.addFull(FullDone{Kind: kindDB, ID: "b", Epoch: "ep", MadeAt: time.Date(2026, 12, 10, 1, 0, 0, 0, loc).Format(time.RFC3339)})
	early := time.Date(2026, 12, 17, 2, 59, 0, 0, loc)
	if k, _ := planFull(l, early, loc, true); k != nil {
		t.Fatalf("before full_hour: %v", k)
	}
	if k, _ := planFull(l, early.Add(2*time.Minute), loc, true); fmt.Sprint(k) != "[db files]" {
		t.Fatalf("at full_hour: %v", k)
	}
	// full_every_days follows the ledger
	l.FullEveryDays = 30
	if k, _ := planFull(l, now, loc, true); k != nil {
		t.Fatalf("30 days: %v", k)
	}
	// unfinished transfers of this epoch resume, nothing new is made
	l.FullsInProgress = []FullTransfer{{LocalID: "x", Kind: kindFiles, Epoch: "ep"}}
	if k, resume := planFull(l, now, loc, true); fmt.Sprint(k) != "[files]" || !resume {
		t.Fatalf("%v %v", k, resume)
	}
}

func TestLedgerFullsKeepLastTenAndRoundTrip(t *testing.T) {
	l := newLedger()
	l.addFull(FullDone{Kind: kindFiles, ID: "files-0", Epoch: "e"})
	for i := 0; i < 14; i++ {
		l.addFull(FullDone{Kind: kindDB, ID: fmt.Sprintf("db-%d", i), Epoch: "e"})
	}
	if len(l.Fulls) != maxFulls {
		t.Fatalf("%d", len(l.Fulls))
	}
	if l.Fulls[len(l.Fulls)-1].ID != "db-13" {
		t.Fatal("newest last")
	}
	if l.lastFull(kindFiles, "e") == nil {
		t.Fatal("the newest copy of each kind is never cut")
	}
	l.FullsInProgress = []FullTransfer{{LocalID: "l1", ID: "srv1", Kind: kindDB, Epoch: "e", Path: "/x", Sha256: "ab", Size: 10, Chunks: 2, ChunksSent: 1}}
	p := filepath.Join(t.TempDir(), "ledger.json")
	if err := saveLedger(p, l); err != nil {
		t.Fatal(err)
	}
	back, err := loadLedger(p)
	if err != nil || len(back.Fulls) != maxFulls || len(back.FullsInProgress) != 1 || back.FullsInProgress[0].ID != "srv1" || back.FullEveryDays != 7 || back.FullHour != 3 {
		t.Fatalf("%+v %v", back, err)
	}
	// a ledger of agent 0.2.0 (no full fields) gets the defaults
	os.WriteFile(p, []byte(`{"version":1,"enabled":true,"epoch":"x","interval_minutes":30,"pieces":[]}`), 0o600)
	old, err := loadLedger(p)
	if err != nil || old.FullEveryDays != 7 || old.FullHour != 3 || !old.Enabled {
		t.Fatalf("%+v %v", old, err)
	}
}

func TestNumberArgAndKinds(t *testing.T) {
	m := map[string]json.RawMessage{}
	json.Unmarshal([]byte(`{"a":3,"b":"5","c":null,"d":900,"e":-4,"f":"x","g":2.9}`), &m)
	for key, want := range map[string]int{"a": 3, "b": 5, "c": 7, "missing": 7, "d": 365, "e": 1, "g": 2} {
		got, err := numberArg(m, key, 7, 1, 365)
		if err != nil || got != want {
			t.Errorf("%s: %d %v, want %d", key, got, err, want)
		}
	}
	if _, err := numberArg(m, "f", 7, 1, 365); err == nil {
		t.Error("text is not a number")
	}
	k := func(s string) []string {
		m := map[string]json.RawMessage{}
		json.Unmarshal([]byte(s), &m)
		out, err := parseKinds(m)
		if err != nil {
			return []string{"ERR"}
		}
		return out
	}
	for in, want := range map[string]string{`{}`: "[db files]", `{"kinds":null}`: "[db files]", `{"kinds":["files","db"]}`: "[db files]",
		`{"kinds":["files"]}`: "[files]", `{"kinds":["DB"]}`: "[db]", `{"kinds":["x"]}`: "[ERR]", `{"kinds":"db"}`: "[ERR]", `{"kinds":[]}`: "[db files]"} {
		if got := fmt.Sprint(k(in)); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestRestoreArgsDropScriptAndSafetyPruning(t *testing.T) {
	m := map[string]json.RawMessage{}
	json.Unmarshal([]byte(fmt.Sprintf(`{"restore_id":"r-1","size":123456,"sha256":"%s"}`, strings.Repeat("ab", 32))), &m)
	r, err := parseRestoreArgs(m)
	if err != nil || r.ID != "r-1" || r.Size != 123456 {
		t.Fatalf("%+v %v", r, err)
	}
	for _, bad := range []string{`{"restore_id":"../x","size":1,"sha256":"` + strings.Repeat("a", 64) + `"}`,
		`{"restore_id":"r","size":0,"sha256":"` + strings.Repeat("a", 64) + `"}`, `{"restore_id":"r","size":5,"sha256":"zz"}`, `{}`} {
		m := map[string]json.RawMessage{}
		json.Unmarshal([]byte(bad), &m)
		if _, err := parseRestoreArgs(m); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	s := dropScript("shop`db", []string{"orders\tBASE TABLE", "v_orders\tVIEW", "we`ird\tBASE TABLE"}, []string{"PROCEDURE\tp1", "FUNCTION\tf1"}, []string{"ev1"})
	for _, want := range []string{"SET SESSION sql_log_bin=0;", "SET FOREIGN_KEY_CHECKS=0;", "DROP TABLE IF EXISTS `shop``db`.`orders`;",
		"DROP VIEW IF EXISTS `shop``db`.`v_orders`;", "DROP TABLE IF EXISTS `shop``db`.`we``ird`;", "DROP PROCEDURE IF EXISTS `shop``db`.`p1`;",
		"DROP FUNCTION IF EXISTS `shop``db`.`f1`;", "DROP EVENT IF EXISTS `shop``db`.`ev1`;"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
	dir := t.TempDir()
	for _, n := range []string{"20261201T000000Z", "20261202T000000Z", "20261203T000000Z", "20261204T000000Z", "20261205T000000Z"} {
		os.WriteFile(filepath.Join(dir, n+".sql.gz"), []byte("x"), 0o600)
	}
	pruneSafety(dir, keepSafetyDumps)
	ents, _ := os.ReadDir(dir)
	if len(ents) != 3 || ents[0].Name() != "20261203T000000Z.sql.gz" {
		t.Fatalf("%v", ents)
	}
}
