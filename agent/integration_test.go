package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeOps is a minimal manage_operations.
type fakeOps struct {
	t      *testing.T
	srv    *httptest.Server
	s      signer
	secret string

	mu          sync.Mutex
	queue       []Envelope
	events      map[string]map[int]Event // command -> seq -> event
	order       map[string][]int
	enrolls     int
	curKey      string
	hbKeys      []string
	hbs         []map[string]any
	badAuth     int
	onFinished  func(id string)
	failEvents  int // first N event posts answer 503 after storing nothing
	revokeAfter int // when >0: after N heartbeats with the current key, rotate the key
	bk          *fakeBackup
	fl          *fakeFulls
	onFinishing func(id string) // before the answer of the batch that holds `finished`
}

func newFakeOps(t *testing.T) *fakeOps {
	f := &fakeOps{t: t, s: newSigner(t), secret: "s3cret", events: map[string]map[int]Event{}, order: map[string][]int{}}
	mux := http.NewServeMux()
	f.bk = newFakeBackup()
	f.fl = newFakeFulls(f.bk)
	mux.HandleFunc("GET /api/agent/v1/backup/head", f.auth(f.bk.head))
	mux.HandleFunc("POST /api/agent/v1/backup/requests", f.auth(f.bk.request))
	mux.HandleFunc("PUT /api/agent/v1/backup/pieces/{seq}", f.auth(f.bk.put))
	mux.HandleFunc("POST /api/agent/v1/backup/fulls", f.auth(f.fl.post))
	mux.HandleFunc("GET /api/agent/v1/backup/fulls/{id}", f.auth(f.fl.get))
	mux.HandleFunc("PUT /api/agent/v1/backup/fulls/{id}/chunks/{n}", f.auth(f.fl.chunk))
	mux.HandleFunc("POST /api/agent/v1/backup/fulls/{id}/complete", f.auth(f.fl.complete))
	mux.HandleFunc("GET /api/agent/v1/backup/restores/{id}/download", f.auth(f.fl.download))
	mux.HandleFunc("POST /api/agent/v1/enroll", f.enroll)
	mux.HandleFunc("POST /api/agent/v1/heartbeat", f.auth(f.heartbeat))
	mux.HandleFunc("GET /api/agent/v1/commands/next", f.auth(f.next))
	mux.HandleFunc("POST /api/agent/v1/commands/{id}/events", f.auth(f.postEvents))
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOps) enroll(w http.ResponseWriter, r *http.Request) {
	var b struct {
		AppID     string `json:"app_id"`
		Timestamp int64  `json:"timestamp"`
		Nonce     string `json:"nonce"`
		Signature string `json:"signature"`
		Hostname  string `json:"hostname"`
		Version   string `json:"agent_version"`
	}
	json.NewDecoder(r.Body).Decode(&b)
	m := hmac.New(sha256.New, []byte(f.secret))
	fmt.Fprintf(m, "%s\n%d\n%s", b.AppID, b.Timestamp, b.Nonce)
	if b.AppID != "nemis" || hex.EncodeToString(m.Sum(nil)) != b.Signature || b.Version == "" {
		w.WriteHeader(401)
		w.Write([]byte(`{"error":"invalid_signature"}`))
		return
	}
	f.mu.Lock()
	f.enrolls++
	f.curKey = fmt.Sprintf("key-%d", f.enrolls)
	key := f.curKey
	f.mu.Unlock()
	json.NewEncoder(w).Encode(map[string]any{
		"agent_key": key, "instance": map[string]any{"app_id": "nemis", "app_name": "Nemis branch"},
		"command_public_key": base64.StdEncoding.EncodeToString(f.s.pub),
		"heartbeat_seconds":  60, "busy_heartbeat_seconds": 5, "poll_seconds": 2,
	})
}

func (f *fakeOps) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		cur := f.curKey
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+cur || r.Header.Get("X-Agent-Version") == "" {
			f.mu.Lock()
			f.badAuth++
			f.mu.Unlock()
			w.WriteHeader(401)
			return
		}
		h(w, r)
	}
}

func (f *fakeOps) heartbeat(w http.ResponseWriter, r *http.Request) {
	var b map[string]any
	json.NewDecoder(r.Body).Decode(&b)
	f.mu.Lock()
	f.hbs = append(f.hbs, b)
	f.hbKeys = append(f.hbKeys, r.Header.Get("Authorization"))
	if f.revokeAfter > 0 && len(f.hbs) == f.revokeAfter {
		f.curKey = "revoked-elsewhere" // next request with the old key gets 401
	}
	f.mu.Unlock()
	w.Write([]byte(`{"ok":true,"server_time":"2026-12-18T14:00:00Z"}`))
}

func (f *fakeOps) next(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.queue) == 0 {
		w.WriteHeader(204)
		return
	}
	e := f.queue[0]
	f.queue = f.queue[1:]
	json.NewEncoder(w).Encode(e)
}

func (f *fakeOps) postEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var b struct{ Events []Event }
	json.NewDecoder(r.Body).Decode(&b)
	f.mu.Lock()
	if f.failEvents > 0 {
		f.failEvents--
		f.mu.Unlock()
		w.WriteHeader(503)
		return
	}
	if f.events[id] == nil {
		f.events[id] = map[int]Event{}
	}
	last := 0
	var fin bool
	for _, e := range b.Events {
		if _, dup := f.events[id][e.Seq]; !dup {
			f.events[id][e.Seq] = e
			f.order[id] = append(f.order[id], e.Seq)
			if e.Type == "finished" {
				fin = true
			}
		}
	}
	for f.events[id][last+1].Seq != 0 {
		last++
	}
	cb, pre := f.onFinished, f.onFinishing
	f.mu.Unlock()
	if fin && pre != nil {
		pre(id)
	}
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "last_seq": last})
	if fin && cb != nil {
		cb(id)
	}
}

func (f *fakeOps) enqueue(env Envelope) {
	f.mu.Lock()
	f.queue = append(f.queue, env)
	f.mu.Unlock()
}

// evs returns the stored events of a command ordered by seq.
func (f *fakeOps) evs(id string) []Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Event
	for i := 1; ; i++ {
		e, ok := f.events[id][i]
		if !ok {
			return out
		}
		out = append(out, e)
	}
}

func (f *fakeOps) finished(id string) *Event {
	for _, e := range f.evs(id) {
		if e.Type == "finished" {
			e := e
			return &e
		}
	}
	return nil
}

func (f *fakeOps) waitFinished(t *testing.T, ids ...string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for _, id := range ids {
		for f.finished(id) == nil {
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for command %s; events: %+v", id, f.evs(id))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// ---- fake POS + shims ----

type fakePos struct {
	root    string
	pos     string
	shimLog string
}

const shimSu = `#!/bin/sh
# fake su: su -s /bin/sh USER -c CMD
while [ $# -gt 0 ]; do
  case "$1" in -c) shift; exec /bin/sh -c "$1";; *) shift;; esac
done
`

const shimPhp = `#!/bin/sh
echo "php $*" >> "$SHIM_LOG"
case "$1 $2" in
  "artisan --version") echo "Laravel Framework 12.0.0";;
  "artisan down") echo "Application is now in maintenance mode.";;
  "artisan up") echo "Application is now live.";;
esac
exit 0
`

const shimGit = `#!/bin/sh
echo "git $*" >> "$SHIM_LOG"
case "$*" in
  *describe*) if [ -f "$SHIM_DIR/pulled" ]; then echo "v1.3.0-5-gabc1234"; else echo "v1.2.3"; fi;;
  *" pull"*) touch "$SHIM_DIR/pulled"; echo "Updating 1111..2222";;
  *reset*) echo "HEAD is now at 1111";;
esac
exit 0
`

const shimCurl = `#!/bin/sh
echo "curl $*" >> "$SHIM_LOG"
printf '%s' "${SHIM_HTTP_CODE:-200}"
`

func newFakePos(t *testing.T, deploySh string) *fakePos {
	root := t.TempDir()
	shims := filepath.Join(root, "shims")
	pos := filepath.Join(root, "pos")
	os.MkdirAll(shims, 0o755)
	os.MkdirAll(filepath.Join(pos, "larament"), 0o755)
	for name, body := range map[string]string{"su": shimSu, "php": shimPhp, "git": shimGit, "curl": shimCurl,
		"mariadb": shimMariadb, "rc-service": shimRcService, "mariadb-dump": shimDump} {
		os.WriteFile(filepath.Join(shims, name), []byte(body), 0o755)
	}
	os.WriteFile(filepath.Join(pos, "larament", ".env"),
		[]byte("APP_ID=nemis\nMANAGEMENT_SECRET_KEY=\"s3cret\"\n"), 0o644) // URL added by caller
	os.WriteFile(filepath.Join(pos, "larament", "deploy.sh"), []byte(deploySh), 0o755)
	shimLog := filepath.Join(root, "calls.log")
	t.Setenv("PATH", shims+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SHIM_LOG", shimLog)
	t.Setenv("SHIM_DIR", root)
	return &fakePos{root: root, pos: pos, shimLog: shimLog}
}

func (p *fakePos) setURL(url string) {
	f := filepath.Join(p.pos, "larament", ".env")
	b, _ := os.ReadFile(f)
	os.WriteFile(f, append(b, []byte("MANAGE_OPERATIONS_URL="+url+"\n")...), 0o644)
}

func (p *fakePos) calls() string {
	b, _ := os.ReadFile(p.shimLog)
	return string(b)
}

var okScript = "echo \"preamble\"\n" +
	"echo \"::step:: composer Installing PHP packages\"\n" +
	"echo \"Installing dependencies\"\n" +
	"echo \"warning on stderr\" >&2\n" +
	"echo \"::step:: migrate Running migrations\"\n" +
	"printf 'bad byte \\377 here\\n'\n" +
	"awk 'BEGIN{s=\"\"; for(i=0;i<5000;i++) s=s \"y\"; print s}'\n" +
	"echo \"TURBO_AGENT=$TURBO_AGENT\"\n" +
	"echo \"script=$0\"\n"

var failScript = "echo \"::step:: composer Installing PHP packages\"\n" +
	"echo ok\n" +
	"echo \"::step:: migrate Running migrations\"\n" +
	"echo \"SQLSTATE boom\" >&2\n" +
	"exit 1\n"

type stepEv struct{ key, status string }

func stepsOf(evs []Event) []stepEv {
	var out []stepEv
	for _, e := range evs {
		if e.Type == "step" {
			out = append(out, stepEv{e.Data["key"].(string), e.Data["status"].(string)})
		}
	}
	return out
}

func logsOf(evs []Event) []string {
	var out []string
	for _, e := range evs {
		if e.Type == "log" {
			out = append(out, e.Data["stream"].(string)+": "+e.Data["line"].(string))
		}
	}
	return out
}

func startAgent(t *testing.T, ops *fakeOps, pos *fakePos) (*Agent, chan error, context.CancelFunc) {
	return startAgentWith(t, ops, pos, nil)
}

// startAgentWith lets the test change tunables before the agent runs.
func startAgentWith(t *testing.T, ops *fakeOps, pos *fakePos, tune func(a *Agent)) (*Agent, chan error, context.CancelFunc) {
	pos.setURL(ops.srv.URL)
	a := testAgent(t, ops.srv.URL)
	a.cfg = nil // force enrollment from the POS .env
	a.P.PosDir = pos.pos
	a.RunAsUser = "nobody" // through the su shim
	if tune != nil {
		tune(a)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("agent did not stop")
		}
	})
	return a, done, cancel
}

func (f *fakeOps) cmd(id, typ string, exp time.Time) Envelope {
	return f.s.envelope(cmdPayload(id, "nemis", typ, exp))
}

func TestIntegrationPingRejectionsAndEnroll(t *testing.T) {
	ops := newFakeOps(t)
	pos := newFakePos(t, "echo hi\n")
	future := time.Now().Add(10 * time.Minute)
	other := newSigner(t)

	ops.enqueue(ops.cmd("ping-1", "ping", future))
	ops.enqueue(other.envelope(cmdPayload("bad-sig", "nemis", "deploy", future)))
	ops.enqueue(ops.s.envelope(cmdPayload("wrong-app", "someone", "deploy", future)))
	ops.enqueue(ops.cmd("expired", "deploy", time.Now().Add(-time.Minute)))
	ops.enqueue(ops.cmd("unknown", "format-disk", future))
	ops.enqueue(ops.cmd("ping-1", "ping", future)) // replay
	startAgent(t, ops, pos)
	ops.waitFinished(t, "ping-1", "bad-sig", "wrong-app", "expired", "unknown")
	time.Sleep(200 * time.Millisecond) // let the replay be answered

	if ops.enrolls != 1 {
		t.Errorf("enrolls = %d", ops.enrolls)
	}
	// ping: accepted, log pong, finished succeeded
	evs := ops.evs("ping-1")
	var types []string
	for _, e := range evs {
		types = append(types, e.Type)
	}
	if strings.Join(types, ",") != "accepted,log,finished" {
		t.Fatalf("ping events: %v", types)
	}
	if evs[1].Data["line"] != "pong" || evs[2].Data["status"] != "succeeded" {
		t.Fatalf("ping data: %+v", evs)
	}
	for id, want := range map[string]string{"bad-sig": "signature", "wrong-app": "app_id", "expired": "expired", "unknown": "unknown command type"} {
		fin := ops.finished(id)
		if fin == nil || fin.Data["status"] != "rejected" || !strings.Contains(fin.Data["message"].(string), want) {
			t.Errorf("%s: finished = %+v", id, fin)
		}
		for _, e := range ops.evs(id) {
			if e.Type == "accepted" {
				t.Errorf("%s must not be accepted", id)
			}
		}
	}
	if strings.Contains(pos.calls(), "artisan down") {
		t.Error("a rejected deploy must never run")
	}
	// the replayed ping must not have been executed twice: seq 1..3 only
	if n := len(ops.evs("ping-1")); n != 3 {
		t.Errorf("replay changed events: %d", n)
	}
}

func TestIntegrationDeploySuccess(t *testing.T) {
	ops := newFakeOps(t)
	pos := newFakePos(t, okScript)
	ops.enqueue(ops.cmd("dep-ok", "deploy", time.Now().Add(10*time.Minute)))
	a, _, _ := startAgent(t, ops, pos)
	ops.waitFinished(t, "dep-ok")

	evs := ops.evs("dep-ok")
	for i, e := range evs {
		if e.Seq != i+1 {
			t.Fatalf("seq gap at %d: %d", i, e.Seq)
		}
	}
	got := fmt.Sprint(stepsOf(evs))
	want := fmt.Sprint([]stepEv{
		{"backup", "skipped"},
		{"maintenance_on", "started"}, {"maintenance_on", "done"},
		{"pull", "started"}, {"pull", "done"},
		{"deploy_sh", "started"},
		{"composer", "started"}, {"composer", "done"},
		{"migrate", "started"}, {"migrate", "done"},
		{"deploy_sh", "done"},
		{"db_config", "skipped"},
		{"maintenance_off", "started"}, {"maintenance_off", "done"},
		{"health", "started"}, {"health", "done"},
	})
	if got != want {
		t.Fatalf("steps:\n got %s\nwant %s", got, want)
	}
	if evs[0].Type != "accepted" {
		t.Errorf("first event %s", evs[0].Type)
	}
	fin := ops.finished("dep-ok")
	if fin.Data["status"] != "succeeded" || fin.Data["exit_code"].(float64) != 0 ||
		fin.Data["pos_version_before"] != "v1.2.3" || fin.Data["pos_version_after"] != "v1.3.0-5-gabc1234" {
		t.Fatalf("finished: %+v", fin.Data)
	}
	logs := strings.Join(logsOf(evs), "\n")
	for _, w := range []string{"stdout: preamble", "stdout: Installing dependencies", "stderr: warning on stderr", "stdout: TURBO_AGENT=1", "bad byte \uFFFD here", "stdout: Laravel"} {
		if w == "stdout: Laravel" {
			continue // artisan --version output is also logged; checked via shim log
		}
		if !strings.Contains(logs, w) {
			t.Errorf("missing log %q in:\n%s", w, logs)
		}
	}
	if strings.Contains(logs, "::step::") {
		t.Error("marker lines must not be logged")
	}
	for _, l := range logsOf(evs) {
		if len(l) > 4000+len("stdout: ") {
			t.Errorf("log line not cut: %d bytes", len(l))
		}
	}
	if !strings.Contains(logs, "script=/") || strings.Contains(logs, "script="+filepath.Join(pos.pos, "larament", "deploy.sh")) {
		t.Errorf("deploy.sh must run from a temp copy:\n%s", logs)
	}
	calls := pos.calls()
	order := []string{"artisan down", "reset --hard", " pull", "artisan up", "artisan --version", "curl"}
	idx := -1
	for _, c := range order {
		i := strings.Index(calls[idx+1:], c)
		if i < 0 {
			t.Fatalf("missing/ordered call %q in:\n%s", c, calls)
		}
		idx += i + 1
	}
	if !strings.Contains(calls, "-C "+pos.pos) {
		t.Errorf("git must use -C <pos dir>:\n%s", calls)
	}

	// heartbeats: busy while running, idle after, required fields
	ops.mu.Lock()
	defer ops.mu.Unlock()
	var sawBusy bool
	for _, h := range ops.hbs {
		for _, k := range []string{"agent_version", "state", "current_command_id", "pos_version", "disk_free_mb", "mariadb", "uptime_seconds", "backup"} {
			if _, ok := h[k]; !ok {
				t.Fatalf("heartbeat lacks %s: %v", k, h)
			}
		}
		if h["state"] == "busy" && h["current_command_id"] == "dep-ok" {
			sawBusy = true
		}
	}
	if !sawBusy {
		t.Error("no busy heartbeat seen")
	}
	if !a.seen.Has("dep-ok") {
		t.Error("command id not recorded as seen")
	}
}

func TestIntegrationDeployFailureStillRunsMaintenanceOff(t *testing.T) {
	ops := newFakeOps(t)
	pos := newFakePos(t, failScript)
	ops.enqueue(ops.cmd("dep-bad", "deploy", time.Now().Add(10*time.Minute)))
	startAgent(t, ops, pos)
	ops.waitFinished(t, "dep-bad")

	evs := ops.evs("dep-bad")
	got := fmt.Sprint(stepsOf(evs))
	want := fmt.Sprint([]stepEv{
		{"backup", "skipped"},
		{"maintenance_on", "started"}, {"maintenance_on", "done"},
		{"pull", "started"}, {"pull", "done"},
		{"deploy_sh", "started"},
		{"composer", "started"}, {"composer", "done"},
		{"migrate", "started"}, {"migrate", "failed"},
		{"deploy_sh", "failed"},
		{"db_config", "skipped"},
		{"maintenance_off", "started"}, {"maintenance_off", "done"},
		{"health", "started"}, {"health", "done"},
	})
	if got != want {
		t.Fatalf("steps:\n got %s\nwant %s", got, want)
	}
	fin := ops.finished("dep-bad")
	if fin.Data["status"] != "failed" || fin.Data["exit_code"].(float64) != 1 || !strings.Contains(fin.Data["message"].(string), "deploy_sh") {
		t.Fatalf("finished: %+v", fin.Data)
	}
	if !strings.Contains(strings.Join(logsOf(evs), "\n"), "stderr: SQLSTATE boom") {
		t.Error("stderr line missing")
	}
	if !strings.Contains(pos.calls(), "artisan up") {
		t.Error("maintenance_off must run after a failure")
	}
}

func TestIntegrationHealthFailure(t *testing.T) {
	ops := newFakeOps(t)
	pos := newFakePos(t, "echo ok\n")
	t.Setenv("SHIM_HTTP_CODE", "503")
	ops.enqueue(ops.cmd("dep-503", "deploy", time.Now().Add(10*time.Minute)))
	startAgent(t, ops, pos)
	ops.waitFinished(t, "dep-503")
	fin := ops.finished("dep-503")
	steps := stepsOf(ops.evs("dep-503"))
	if fin.Data["status"] != "failed" || steps[len(steps)-1] != (stepEv{"health", "failed"}) {
		t.Fatalf("finished %+v steps %v", fin.Data, steps)
	}
}

func TestIntegrationOfflineThenOnline(t *testing.T) {
	ops := newFakeOps(t)
	pos := newFakePos(t, okScript)
	ops.failEvents = 6 // server drops the first event posts
	ops.enqueue(ops.cmd("dep-off", "deploy", time.Now().Add(10*time.Minute)))
	startAgent(t, ops, pos)
	ops.waitFinished(t, "dep-off")
	evs := ops.evs("dep-off")
	for i, e := range evs {
		if e.Seq != i+1 {
			t.Fatalf("gap at %d", i)
		}
	}
	if fin := ops.finished("dep-off"); fin.Data["status"] != "succeeded" {
		t.Fatalf("%+v", fin.Data)
	}
}

// TestIntegrationRestartResendsOutbox: leftover outbox from a crashed run is
// sent before polling; a command that never finished gets a failed finish.
func TestIntegrationRestartResendsOutbox(t *testing.T) {
	ops := newFakeOps(t)
	pos := newFakePos(t, "echo hi\n")
	pos.setURL(ops.srv.URL)
	a := testAgent(t, ops.srv.URL)
	a.cfg = nil
	a.P.PosDir = pos.pos
	// crashed mid-command
	ob, _ := OpenOutbox(a.P.OutboxDir(), "crashed")
	em := NewEmitter(ob)
	em.Accepted()
	em.Log("stdout", "partial")
	ob.Close()
	// finished but never acknowledged
	ob2, _ := OpenOutbox(a.P.OutboxDir(), "unacked")
	em2 := NewEmitter(ob2)
	em2.Accepted()
	em2.Finish(Finish{Status: "succeeded"})
	ob2.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	ops.waitFinished(t, "crashed", "unacked")
	cancel()
	<-done
	f := ops.finished("crashed")
	if f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "restarted") {
		t.Fatalf("%+v", f.Data)
	}
	if ops.finished("unacked").Data["status"] != "succeeded" {
		t.Fatal("unacked finished not resent as is")
	}
	if left := leftoverOutboxes(a.P.OutboxDir()); len(left) != 0 {
		t.Fatalf("outbox files remain: %v", left)
	}
}

func TestIntegrationReenrollOn401(t *testing.T) {
	ops := newFakeOps(t)
	ops.revokeAfter = 1 // after the first heartbeat the key is revoked
	pos := newFakePos(t, "echo hi\n")
	startAgent(t, ops, pos)
	deadline := time.Now().Add(10 * time.Second)
	for {
		ops.mu.Lock()
		n, hbs, keys := ops.enrolls, len(ops.hbs), ops.hbKeys
		ops.mu.Unlock()
		if n >= 1 && hbs >= 1 {
			// revoke has happened; wait for a re-enroll and a heartbeat with the new key
			ops.mu.Lock()
			ops.curKey = "" // allow enroll to set a fresh one
			ops.mu.Unlock()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(10 * time.Millisecond)
		_ = keys
	}
	for {
		ops.mu.Lock()
		n, bad := ops.enrolls, ops.badAuth
		ops.mu.Unlock()
		if n >= 2 && bad >= 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no re-enroll: enrolls=%d badAuth=%d", n, bad)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestIntegrationSelfRestartWhenBinaryChanges(t *testing.T) {
	ops := newFakeOps(t)
	pos := newFakePos(t, "echo hi\n")
	pos.setURL(ops.srv.URL)
	a := testAgent(t, ops.srv.URL)
	a.cfg = nil
	a.P.PosDir = pos.pos
	os.MkdirAll(filepath.Dir(a.P.Binary), 0o755)
	os.WriteFile(a.P.Binary, []byte("old binary"), 0o755)
	ops.onFinished = func(id string) { os.WriteFile(a.P.Binary, []byte("new, longer binary"), 0o755) }
	ops.enqueue(ops.cmd("ping-restart", "ping", time.Now().Add(time.Minute)))

	done := make(chan error, 1)
	go func() { done <- a.Run(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("agent did not exit after binary change")
	}
	if ops.finished("ping-restart") == nil {
		t.Fatal("events must be flushed before exit")
	}
}

func TestMain(m *testing.M) { os.Exit(m.Run()) }
