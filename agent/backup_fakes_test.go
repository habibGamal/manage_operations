package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- fake MariaDB: shell shims over a directory of fake binlog files ----

const shimFakeDBLib = `# shared helpers of the fake mariadb / rc-service shims
D="$FAKE_DB"
active() { [ -f "$D/state/active" ]; }
newfile() {
  n=$(cat "$D/state/cur"); n=$((n+1)); echo "$n" > "$D/state/cur.tmp"; mv "$D/state/cur.tmp" "$D/state/cur"
  f=$(printf 'binlog.%06d' "$n")
  printf 'HEADER %s\n' "$f" > "$D/binlogs/$f"
  echo "[0-1-$(cat "$D/state/seqno")]" > "$D/state/gtid.$f"
}
`

const shimMariadb = `#!/bin/sh
# fake mariadb client: mariadb -N -B -e 'SQL'
[ -n "$FAKE_DB" ] || { echo "mariadb: not installed" >&2; exit 127; }
. "$(dirname "$0")/fakedb-lib.sh"
q=""; dbarg=""
while [ $# -gt 0 ]; do
  case "$1" in
    -e) shift; q="$1";;
    -*) ;;
    *) dbarg="$1";;
  esac
  shift
done
echo "$q" >> "$D/calls.log"
if [ -f "$D/down" ]; then echo "ERROR 2002 (HY000): Can't connect to local server through socket '/run/mysqld/mysqld.sock' (2)" >&2; exit 1; fi
need() { active || { echo "ERROR 1381 (HY000) at line 1: You are not using binary logging" >&2; exit 1; }; }
if [ -z "$q" ]; then  # a script on stdin
  tmp=$(mktemp); cat > "$tmp"
  if grep -q 'WITH CONSISTENT SNAPSHOT' "$tmp"; then  # the verify script (protocol 9.1)
    cp "$tmp" "$D/verify-script.sql"; rm -f "$tmp"
    if [ -f "$D/verify_fail" ]; then echo "ERROR 1045 (28000): Access denied" >&2; exit 1; fi
    need
    newfile
    printf '%s\t345\t\t\n' "$(printf 'binlog.%06d' "$(cat "$D/state/cur")")"
    printf 'N\t2026-12-19 00:00:04\n'
    n=$(grep -c "^SELECT 'T'," "$D/verify-script.sql")
    i=0; while [ "$i" -lt "$n" ]; do printf 'T\t%s\t%s\n' "$((i+3))" "$((1000+i))"; i=$((i+1)); done
    if [ -f "$D/verify_schema_changed" ]; then printf 'C\torders\tid\tint\n'; else cat "$D/verify_schema" 2>/dev/null; fi
    exit 0
  fi
  mkdir -p "$D/imports"; n=$(printf %03d "$(ls "$D/imports" | wc -l | tr -d ' ')")
  mv "$tmp" "$D/imports/$n.sql"; echo "$dbarg" > "$D/imports/$n.db"
  if grep -q BROKEN "$D/imports/$n.sql"; then echo "ERROR 1064 (42000) at line 7: You have an error in your SQL syntax" >&2; exit 1; fi
  exit 0
fi
need() { active || { echo "ERROR 1381 (HY000) at line 1: You are not using binary logging" >&2; exit 1; }; }
case "$q" in
  "SELECT @@log_bin, @@binlog_format, @@sync_binlog")
    if active; then printf '1\tROW\t1\n'; else printf '0\tMIXED\t0\n'; fi ;;
  "SELECT @@log_bin_basename, @@datadir")
    printf '%s\t%s\n' "$D/binlogs/binlog" "$D/data/" ;;
  "FLUSH BINARY LOGS")
    need
    if [ -f "$D/fail_flush" ]; then echo "ERROR 1 (HY000): flush failed" >&2; exit 1; fi
    newfile ;;
  "SHOW BINARY LOGS")
    need
    for f in $(ls "$D/binlogs" | sort); do printf '%s\t%s\n' "$f" "$(wc -c < "$D/binlogs/$f" | tr -d ' ')"; done ;;
  "SHOW BINLOG EVENTS IN '"*"' LIMIT 5")
    need
    f=$(echo "$q" | sed "s/.*IN '\([^']*\)'.*/\1/")
    [ -f "$D/state/gtid.$f" ] || { echo "ERROR 1220 (HY000): Error when executing command SHOW BINLOG EVENTS: Could not find target log" >&2; exit 1; }
    g=$(cat "$D/state/gtid.$f")
    printf '%s\t4\tFormat_desc\t1\t256\tServer ver: 11.4.5-MariaDB-log, Binlog ver: 4\n' "$f"
    printf '%s\t256\tGtid_list\t1\t299\t%s\n' "$f" "$g"
    printf '%s\t299\tBinlog_checkpoint\t1\t342\t%s\n' "$f" "$f" ;;
  "PURGE BINARY LOGS TO '"*"'")
    need
    t=$(echo "$q" | sed "s/.*TO '\([^']*\)'.*/\1/")
    for f in $(ls "$D/binlogs" | sort); do [ "$f" = "$t" ] && break; rm -f "$D/binlogs/$f"; done ;;
  "SELECT 'C', c.TABLE_NAME"*)
    cat "$D/verify_schema" 2>/dev/null ;;
  "SELECT TABLE_NAME, TABLE_TYPE FROM information_schema.TABLES WHERE TABLE_SCHEMA = '"*)
    printf 'orders\tBASE TABLE\nv_orders\tVIEW\n' ;;
  "SELECT ROUTINE_TYPE, ROUTINE_NAME FROM information_schema.ROUTINES"*)
    printf 'PROCEDURE\tp1\n' ;;
  "SELECT EVENT_NAME FROM information_schema.EVENTS"*) ;;
  *) echo "unsupported query: $q" >&2; exit 1 ;;
esac
`

const shimRcService = `#!/bin/sh
[ -n "$FAKE_DB" ] || { echo "rc-service: not installed" >&2; exit 127; }
. "$(dirname "$0")/fakedb-lib.sh"
echo "rc-service $*" >> "$D/calls.log"
if [ -f "$D/restart_fails" ]; then echo "rc-service: mariadb failed to start" >&2; exit 1; fi
if [ "$1 $2" = "mariadb restart" ]; then
  echo "restarting mariadb"
  if [ -f "$D/mycnf/turbo-backup.cnf" ]; then touch "$D/state/active"; fi
  if active; then newfile; fi   # a start with the binary log on opens a new file
fi
`

const shimDump = `#!/bin/sh
# fake mariadb-dump: header like the real one (--master-data=2 --gtid), random body
[ -n "$FAKE_DB" ] || { echo "mariadb-dump: not installed" >&2; exit 127; }
. "$(dirname "$0")/fakedb-lib.sh"
echo "mariadb-dump $*" >> "$D/calls.log"
if [ -f "$D/dump_fail" ]; then echo "mariadb-dump: Got error: 1045: Access denied for user 'root'" >&2; exit 2; fi
case "$*" in *--flush-logs*) active && newfile;; esac
if [ ! -f "$D/dump_noheader" ]; then
  echo "-- MariaDB dump 10.19  Distrib 11.4.5-MariaDB, for Linux (x86_64)"
  echo "-- Host: localhost    Database: turbo_db"
  echo "-- Server version	11.4.5-MariaDB-log"
  echo "--"
  echo "-- Position to start replication or point-in-time recovery from"
  echo "--"
  echo "-- CHANGE MASTER TO MASTER_LOG_FILE='$(printf 'binlog.%06d' "$(cat "$D/state/cur")")', MASTER_LOG_POS=389;"
fi
echo "CREATE TABLE orders (id int);"
head -c "${FAKE_DUMP_BYTES:-6000}" /dev/urandom | base64
# like the real one, the gtid position comes after the data
if [ ! -f "$D/dump_noheader" ]; then
  echo "-- Gtid position to go with a start the replication"
  echo "-- SET GLOBAL gtid_slave_pos='0-1-$(cat "$D/state/seqno")';"
fi
`

type fakeDB struct {
	t   *testing.T
	dir string
}

// newFakeDB creates the directory the shims work in and points FAKE_DB at it.
// Call it before newFakePos is used by an agent (the shims live in the pos shims dir).
func newFakeDB(t *testing.T, pos *fakePos) *fakeDB {
	d := &fakeDB{t: t, dir: t.TempDir()}
	for _, sub := range []string{"binlogs", "state", "mycnf", "data"} {
		os.MkdirAll(filepath.Join(d.dir, sub), 0o755)
	}
	os.WriteFile(filepath.Join(d.dir, "state", "cur"), []byte("0\n"), 0o644)
	os.WriteFile(filepath.Join(d.dir, "state", "seqno"), []byte("100\n"), 0o644)
	os.WriteFile(filepath.Join(filepath.Dir(pos.shimLog), "shims", "fakedb-lib.sh"), []byte(shimFakeDBLib), 0o644)
	t.Setenv("FAKE_DB", d.dir)
	return d
}

func (d *fakeDB) binlogs() string { return filepath.Join(d.dir, "binlogs") }
func (d *fakeDB) mycnf() string   { return filepath.Join(d.dir, "mycnf") }

func (d *fakeDB) flag(name string, on bool) {
	p := filepath.Join(d.dir, name)
	if on {
		os.WriteFile(p, nil, 0o644)
	} else {
		os.Remove(p)
	}
}

func (d *fakeDB) num(name string) int {
	b, _ := os.ReadFile(filepath.Join(d.dir, "state", name))
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

func (d *fakeDB) current() string { return fmt.Sprintf("binlog.%06d", d.num("cur")) }

// insert appends n fake transactions to the open binlog file.
func (d *fakeDB) insert(n int) {
	d.t.Helper()
	f, err := os.OpenFile(filepath.Join(d.binlogs(), d.current()), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		d.t.Fatal(err)
	}
	seq := d.num("seqno")
	for i := 0; i < n; i++ {
		seq++
		fmt.Fprintf(f, "TRX 0-1-%d %s\n", seq, strings.Repeat("row-data ", 40))
	}
	f.Close()
	os.WriteFile(filepath.Join(d.dir, "state", "seqno"), []byte(strconv.Itoa(seq)+"\n"), 0o644)
}

func (d *fakeDB) read(name string) []byte {
	b, err := os.ReadFile(filepath.Join(d.binlogs(), name))
	if err != nil {
		d.t.Fatal(err)
	}
	return b
}

func (d *fakeDB) calls() string {
	b, _ := os.ReadFile(filepath.Join(d.dir, "calls.log"))
	return string(b)
}

func (d *fakeDB) count(q string) int {
	n := 0
	for _, l := range strings.Split(d.calls(), "\n") {
		if l == q {
			n++
		}
	}
	return n
}

// ---- fake manage_operations backup endpoints (protocol 7.5 / 7.6) ----

type srvPiece struct {
	seq            int
	sha, chain     string
	file, from, to string
	body           []byte
	epoch, prevHdr string
	rawSize        string
}

type putAttempt struct {
	seq    int
	status int
	code   string
}

type fakeBackup struct {
	mu       sync.Mutex
	enabled  bool
	epoch    string
	interval int
	pieces   []srvPiece
	fullDays int // head's full_every_days / full_hour when > 0
	fullHour int

	// fault injection
	down             bool                // abort every backup connection
	dropResponseOnce bool                // store the next piece, then kill the connection (lost 201)
	badChain         bool                // answer receipts with a wrong chain
	rejectSha        int                 // answer the next N uploads with 422 sha_mismatch
	hold             chan struct{}       // when set, PUT blocks until closed
	onPut            func(s *fakeBackup) // runs once under the lock at the next PUT, then clears

	attempts []putAttempt
	headHits int

	// local API forwarding (9.3) and head's last_verify
	lastVerify any // JSON object or nil
	reqs       []map[string]any
	reqStatus  int    // answer of POST /backup/requests; 0 = 201 {"command_id":"cmd-N"}
	reqBody    string // body for reqStatus
}

func newFakeBackup() *fakeBackup { return &fakeBackup{} }

func (s *fakeBackup) setWish(enabled bool, epoch string, interval int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch != s.epoch {
		s.pieces = nil
	}
	s.enabled, s.epoch, s.interval = enabled, epoch, interval
}

func (s *fakeBackup) truncate(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n < len(s.pieces) {
		s.pieces = s.pieces[:n]
	}
}

func (s *fakeBackup) set(fn func(s *fakeBackup)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
}

func (s *fakeBackup) stored() []srvPiece {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]srvPiece(nil), s.pieces...)
}

func (s *fakeBackup) attemptsFor(seq int) []putAttempt {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []putAttempt
	for _, a := range s.attempts {
		if a.seq == seq {
			out = append(out, a)
		}
	}
	return out
}

func (s *fakeBackup) head(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.headHits++
	if s.down {
		s.mu.Unlock()
		panic(http.ErrAbortHandler)
	}
	var epoch any
	if s.epoch != "" {
		epoch = s.epoch
	}
	h := map[string]any{"enabled": s.enabled, "epoch": epoch, "interval_minutes": s.interval,
		"last_seq": len(s.pieces), "last_chain": "", "last_gtid_to": ""}
	if s.fullDays > 0 {
		h["full_every_days"], h["full_hour"] = s.fullDays, s.fullHour
	}
	if n := len(s.pieces); n > 0 {
		h["last_chain"], h["last_gtid_to"] = s.pieces[n-1].chain, s.pieces[n-1].to
	}
	h["last_verify"] = s.lastVerify
	s.mu.Unlock()
	json.NewEncoder(w).Encode(h)
}

func (s *fakeBackup) request(w http.ResponseWriter, r *http.Request) {
	var m map[string]any
	json.NewDecoder(r.Body).Decode(&m)
	s.mu.Lock()
	s.reqs = append(s.reqs, m)
	n, st, body := len(s.reqs), s.reqStatus, s.reqBody
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if st == 0 {
		w.WriteHeader(201)
		fmt.Fprintf(w, `{"command_id":"cmd-%d"}`, n)
		return
	}
	w.WriteHeader(st)
	w.Write([]byte(body))
}

func (s *fakeBackup) put(w http.ResponseWriter, r *http.Request) {
	seq, _ := strconv.Atoi(r.PathValue("seq"))
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	hold := s.hold
	s.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	s.mu.Lock()
	reply := func(status int, v any, code string) {
		s.attempts = append(s.attempts, putAttempt{seq, status, code})
		s.mu.Unlock()
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	if s.down {
		s.mu.Unlock()
		panic(http.ErrAbortHandler)
	}
	if s.onPut != nil {
		fn := s.onPut
		s.onPut = nil
		fn(s)
	}
	h := r.Header
	// the contract's headers must all be present
	for _, k := range []string{"X-Backup-Epoch", "X-Piece-Sha256", "X-Binlog-File", "X-Gtid-From", "X-Gtid-To", "X-Raw-Size"} {
		if _, ok := h[k]; !ok || h.Get(k) == "" && k != "X-Gtid-From" && k != "X-Gtid-To" {
			reply(400, map[string]string{"error": "missing_header_" + k}, "missing header")
			return
		}
	}
	if _, ok := h["X-Prev-Chain"]; !ok {
		reply(400, map[string]string{"error": "missing_header_X-Prev-Chain"}, "missing header")
		return
	}
	if h.Get("Content-Type") != "application/octet-stream" {
		reply(400, map[string]string{"error": "bad_content_type"}, "content type")
		return
	}
	if h.Get("X-Backup-Epoch") != s.epoch || !s.enabled {
		reply(409, map[string]any{"error": "wrong_epoch", "epoch": s.epoch}, "wrong_epoch")
		return
	}
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])
	if s.rejectSha > 0 {
		s.rejectSha--
		reply(422, map[string]string{"error": "sha_mismatch"}, "sha_mismatch")
		return
	}
	if sha != h.Get("X-Piece-Sha256") {
		reply(422, map[string]string{"error": "sha_mismatch"}, "sha_mismatch")
		return
	}
	receipt := func(p srvPiece, status string) map[string]any {
		chain := p.chain
		if s.badChain {
			chain = strings.Repeat("0", 64)
		}
		return map[string]any{"seq": p.seq, "sha256": p.sha, "chain": chain, "status": status, "received_at": time.Now().UTC().Format(time.RFC3339)}
	}
	if seq >= 1 && seq <= len(s.pieces) {
		p := s.pieces[seq-1]
		if p.sha == sha {
			reply(200, receipt(p, "already_stored"), "already_stored")
		} else {
			reply(409, map[string]string{"error": "seq_conflict"}, "seq_conflict")
		}
		return
	}
	if seq != len(s.pieces)+1 {
		reply(409, map[string]any{"error": "unexpected_seq", "expected_seq": len(s.pieces) + 1}, "unexpected_seq")
		return
	}
	prevChain := ""
	if seq > 1 {
		prev := s.pieces[seq-2]
		prevChain = prev.chain
		if h.Get("X-Gtid-From") != prev.to {
			reply(409, map[string]string{"error": "gtid_gap"}, "gtid_gap")
			return
		}
		if h.Get("X-Prev-Chain") != prev.chain {
			reply(409, map[string]string{"error": "chain_mismatch"}, "chain_mismatch")
			return
		}
	}
	cs := sha256.Sum256([]byte(prevChain + sha))
	p := srvPiece{seq: seq, sha: sha, chain: hex.EncodeToString(cs[:]), file: h.Get("X-Binlog-File"),
		from: h.Get("X-Gtid-From"), to: h.Get("X-Gtid-To"), body: body, epoch: h.Get("X-Backup-Epoch"),
		prevHdr: h.Get("X-Prev-Chain"), rawSize: h.Get("X-Raw-Size")}
	s.pieces = append(s.pieces, p)
	if s.dropResponseOnce {
		s.dropResponseOnce = false
		s.attempts = append(s.attempts, putAttempt{seq, 0, "response_lost"})
		s.mu.Unlock()
		panic(http.ErrAbortHandler)
	}
	reply(201, receipt(p, "stored"), "stored")
}

func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// ---- test environment ----

type bkEnv struct {
	t   *testing.T
	ops *fakeOps
	pos *fakePos
	db  *fakeDB
	a   *Agent
}

// newBkEnv starts an agent against the fake server and the fake database.
// tune runs before the agent starts. binlog stays inactive until apply_config.
func newBkEnv(t *testing.T, tune func(a *Agent)) *bkEnv {
	ops := newFakeOps(t)
	pos := newFakePos(t, okScript)
	db := newFakeDB(t, pos)
	e := &bkEnv{t: t, ops: ops, pos: pos, db: db}
	e.a, _, _ = startAgentWith(t, ops, pos, func(a *Agent) {
		a.P.MyCnfDir = db.mycnf()
		a.BackupTick = 20 * time.Millisecond
		a.BackupRecheck = 60 * time.Millisecond
		a.BackupNowTimeout = 3 * time.Second
		a.BackupStepTimeout = 3 * time.Second
		a.DBVerifyTimeout = 2 * time.Second
		a.DBVerifyDelay = 20 * time.Millisecond
		a.FullOff = true // full copy tests turn it on
		if tune != nil {
			tune(a)
		}
	})
	return e
}

var cmdSeq int

// cmd queues a signed command with the given args JSON and waits for it to finish.
func (e *bkEnv) cmd(id, typ, args string) *Event {
	e.t.Helper()
	p := cmdPayload(id, "nemis", typ, time.Now().Add(10*time.Minute))
	var m any
	if args != "" {
		json.Unmarshal([]byte(args), &m)
		p["args"] = m
	}
	e.ops.enqueue(e.ops.s.envelope(p))
	e.ops.waitFinished(e.t, id)
	return e.ops.finished(id)
}

func (e *bkEnv) mustSucceed(id, typ, args string) *Event {
	e.t.Helper()
	f := e.cmd(id, typ, args)
	if f.Data["status"] != "succeeded" {
		e.t.Fatalf("%s %s: %+v", typ, id, f.Data)
	}
	return f
}

// enableAndActivate walks the normal path: server wish + backup.enable
// (needs_restart) + backup.apply_config -> active.
func (e *bkEnv) enableAndActivate(epoch string, interval int) {
	e.t.Helper()
	e.ops.bk.setWish(true, epoch, interval)
	e.mustSucceed(epoch, "backup.enable", fmt.Sprintf(`{"interval_minutes": %d}`, interval))
	e.mustSucceed("apply-"+epoch, "backup.apply_config", "")
	e.waitBackup("state active", func(b map[string]any) bool { return b["state"] == "active" && b["epoch"] == epoch })
}

func (e *bkEnv) backupHB() map[string]any {
	e.ops.mu.Lock()
	defer e.ops.mu.Unlock()
	if len(e.ops.hbs) == 0 {
		return nil
	}
	b, _ := e.ops.hbs[len(e.ops.hbs)-1]["backup"].(map[string]any)
	return b
}

func (e *bkEnv) waitBackup(what string, cond func(b map[string]any) bool) map[string]any {
	e.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if b := e.backupHB(); b != nil && cond(b) {
			return b
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("timeout waiting for backup heartbeat: %s; last: %v", what, e.backupHB())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *bkEnv) waitStored(n int) []srvPiece {
	e.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if p := e.ops.bk.stored(); len(p) >= n {
			return p
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("timeout waiting for %d stored pieces, have %d; attempts %+v", n, len(e.ops.bk.stored()), e.ops.bk.attempts)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *bkEnv) ledger() *Ledger { return e.a.bk.snapshot() }

// checkChain recomputes the receipt chain of the stored pieces independently.
func checkPieces(t *testing.T, pieces []srvPiece) {
	t.Helper()
	prev := ""
	for i, p := range pieces {
		if p.seq != i+1 {
			t.Fatalf("piece %d has seq %d", i, p.seq)
		}
		sum := sha256.Sum256(p.body)
		if hex.EncodeToString(sum[:]) != p.sha {
			t.Fatalf("piece %d: stored sha differs from body", p.seq)
		}
		cs := sha256.Sum256([]byte(prev + p.sha))
		if hex.EncodeToString(cs[:]) != p.chain {
			t.Fatalf("piece %d: chain mismatch", p.seq)
		}
		if p.prevHdr != prev {
			t.Fatalf("piece %d: X-Prev-Chain %q, want %q", p.seq, p.prevHdr, prev)
		}
		if i > 0 && pieces[i-1].to != p.from {
			t.Fatalf("piece %d: gtid_from %s != previous gtid_to %s", p.seq, p.from, pieces[i-1].to)
		}
		prev = p.chain
	}
}

// waitFirstFile waits until the epoch has its first file (the epoch's own FLUSH is done).
func (e *bkEnv) waitFirstFile() string {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if f := e.ledger().EpochFirstFile; f != "" {
			return f
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("epoch never got a first file: %+v", e.ledger())
		}
		time.Sleep(5 * time.Millisecond)
	}
}
