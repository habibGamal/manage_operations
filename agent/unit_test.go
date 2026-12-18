package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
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
	"unicode/utf8"
)

func TestParseEnv(t *testing.T) {
	src := "\ufeff# comment\n" +
		"APP_ID=nemis\n" +
		"export MANAGE_OPERATIONS_URL=\"https://ops.example.com/\"  # trailing\n" +
		"MANAGEMENT_SECRET_KEY='abc#def'\n" +
		"EMPTY=\n" +
		"WITH_COMMENT=value # a comment\n" +
		"HASH=va#lue\n" +
		"ESC=\"a\\\"b\\nc\"\r\n" +
		"  SPACED = x y \n" +
		"garbage line\n" +
		"=novalue\n"
	got := parseEnv(strings.NewReader(src))
	want := map[string]string{
		"APP_ID": "nemis", "MANAGE_OPERATIONS_URL": "https://ops.example.com/",
		"MANAGEMENT_SECRET_KEY": "abc#def", "EMPTY": "", "WITH_COMMENT": "value",
		"HASH": "va#lue", "ESC": "a\"b\nc", "SPACED": "x y",
	}
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Errorf("%s = %q (present=%v), want %q", k, g, ok, v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d keys, want %d: %v", len(got), len(want), got)
	}
}

func TestEnrollSignatureFormat(t *testing.T) {
	// Vector computed independently: hex HMAC-SHA256("secret", "nemis\n1797595794\nb3f1c0e2a9d84d6f").
	got := enrollSignature("secret", "nemis", 1797595794, "b3f1c0e2a9d84d6f")
	if got != "68ffb1a5e0666fc1e960776c22113200c85d62f0ec4639b4077b799e104036be" {
		t.Fatalf("signature = %s", got)
	}
	if n := newNonce(); len(n) != 16 {
		t.Fatalf("nonce %q", n)
	}
}

type signer struct {
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
}

func newSigner(t testing.TB) signer {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return signer{pub, priv}
}

func (s signer) envelope(payload map[string]any) Envelope {
	b, _ := json.Marshal(payload)
	return Envelope{
		Payload:   base64.StdEncoding.EncodeToString(b),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(s.priv, b)),
	}
}

func cmdPayload(id, app, typ string, exp time.Time) map[string]any {
	return map[string]any{
		"id": id, "app_id": app, "type": typ, "args": map[string]any{},
		"issued_at": time.Now().UTC().Format(time.RFC3339), "expires_at": exp.UTC().Format(time.RFC3339),
	}
}

func TestVerifyEnvelope(t *testing.T) {
	s := newSigner(t)
	other := newSigner(t)
	seen := LoadSeen(filepath.Join(t.TempDir(), "seen.json"))
	now := time.Now()
	future := now.Add(5 * time.Minute)

	cmd, rej := VerifyEnvelope(s.envelope(cmdPayload("c1", "nemis", "ping", future)), s.pub, "nemis", now, seen)
	if rej != nil || cmd.ID != "c1" || cmd.Type != "ping" {
		t.Fatalf("good envelope rejected: %v", rej)
	}

	cases := []struct {
		name string
		env  Envelope
		want string
		id   string
	}{
		{"bad signature", other.envelope(cmdPayload("c2", "nemis", "ping", future)), "signature", "c2"},
		{"wrong app", s.envelope(cmdPayload("c3", "other", "ping", future)), "app_id", "c3"},
		{"expired", s.envelope(cmdPayload("c4", "nemis", "ping", now.Add(-time.Second))), "expired", "c4"},
		{"unknown type", s.envelope(cmdPayload("c5", "nemis", "rm-rf", future)), "unknown command type", "c5"},
		{"not base64", Envelope{Payload: "!!!", Signature: "x"}, "base64", ""},
	}
	for _, c := range cases {
		_, rej := VerifyEnvelope(c.env, s.pub, "nemis", now, seen)
		if rej == nil || !strings.Contains(rej.Reason, c.want) || rej.CommandID != c.id {
			t.Errorf("%s: got %+v, want reason containing %q id %q", c.name, rej, c.want, c.id)
		}
	}

	// tampered payload with the original signature
	good := s.envelope(cmdPayload("c6", "nemis", "ping", future))
	raw, _ := base64.StdEncoding.DecodeString(good.Payload)
	tampered := strings.Replace(string(raw), `"ping"`, `"deploy"`, 1)
	good.Payload = base64.StdEncoding.EncodeToString([]byte(tampered))
	if _, rej := VerifyEnvelope(good, s.pub, "nemis", now, seen); rej == nil || !strings.Contains(rej.Reason, "signature") {
		t.Errorf("tampered payload accepted: %v", rej)
	}

	// replay
	if err := seen.Add("c1"); err != nil {
		t.Fatal(err)
	}
	if _, rej := VerifyEnvelope(s.envelope(cmdPayload("c1", "nemis", "ping", future)), s.pub, "nemis", now, seen); rej == nil || !strings.Contains(rej.Reason, "replay") {
		t.Errorf("replay accepted: %v", rej)
	}
}

func TestSeenKeepsLast500AndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen.json")
	s := LoadSeen(path)
	for i := 0; i < 520; i++ {
		s.Add(fmt.Sprintf("id-%d", i))
	}
	s2 := LoadSeen(path)
	if s2.Has("id-0") || s2.Has("id-19") || !s2.Has("id-20") || !s2.Has("id-519") {
		t.Fatal("expected only the last 500 ids")
	}
}

func TestParseMarker(t *testing.T) {
	cases := []struct {
		in, key, label string
		ok             bool
	}{
		{"::step:: composer Installing PHP packages", "composer", "Installing PHP packages", true},
		{"  ::step::  migrate   Running   migrations  ", "migrate", "Running migrations", true},
		{"::step:: only", "only", "only", true},
		{"::step::", "", "", false},
		{"hello ::step:: x y", "", "", false},
		{"normal line", "", "", false},
	}
	for _, c := range cases {
		k, l, ok := parseMarker(c.in)
		if k != c.key || l != c.label || ok != c.ok {
			t.Errorf("parseMarker(%q) = %q,%q,%v", c.in, k, l, ok)
		}
	}
}

func TestLineWriter(t *testing.T) {
	var lines []string
	w := &lineWriter{stream: "stdout", emit: func(_, l string) { lines = append(lines, l) }}
	w.Write([]byte("one\ntw"))
	w.Write([]byte("o\r\nthree\rprogress 50%\rprogress 100%\n"))
	w.Write([]byte("bad \xff\xfe bytes\n"))
	w.Write([]byte(strings.Repeat("x", 9000) + "\n"))
	w.Write([]byte(strings.Repeat("é", 3000) + "\n")) // 6000 bytes, 2-byte runes
	w.Write([]byte("tail without newline"))
	w.Flush()
	want := []string{"one", "two", "three", "progress 50%", "progress 100%", "bad \uFFFD bytes"}
	for i, wl := range want {
		if lines[i] != wl {
			t.Errorf("line %d = %q, want %q", i, lines[i], wl)
		}
	}
	if len(lines[6]) != 4000 {
		t.Errorf("long line length %d", len(lines[6]))
	}
	if len(lines[7]) != 4000 || !utf8.ValidString(lines[7]) {
		t.Errorf("multibyte line length %d valid=%v", len(lines[7]), utf8.ValidString(lines[7]))
	}
	if lines[len(lines)-1] != "tail without newline" {
		t.Errorf("last = %q", lines[len(lines)-1])
	}
}

func TestOutboxPersistAndAck(t *testing.T) {
	dir := t.TempDir()
	ob, _ := OpenOutbox(dir, "cmd1")
	ob.Add("accepted", nil)
	ob.Add("log", map[string]any{"stream": "stdout", "line": "hi"})
	ob.Close()

	ob2, _ := OpenOutbox(dir, "cmd1") // simulated restart
	ev := ob2.Pending(0)
	if len(ev) != 2 || ev[0].Seq != 1 || ev[1].Seq != 2 {
		t.Fatalf("reloaded events: %+v", ev)
	}
	e := ob2.Add("finished", map[string]any{"status": "succeeded"})
	if e.Seq != 3 {
		t.Fatalf("seq continues after reload, got %d", e.Seq)
	}
	ob2.Ack(2)
	if len(ob2.Pending(0)) != 1 || ob2.Done() {
		t.Fatal("partial ack")
	}
	if _, err := os.Stat(filepath.Join(dir, "cmd1.jsonl")); err != nil {
		t.Fatal("file must remain until finished is acked")
	}
	ob2.Ack(3)
	if !ob2.Done() {
		t.Fatal("not done")
	}
	if _, err := os.Stat(filepath.Join(dir, "cmd1.jsonl")); !os.IsNotExist(err) {
		t.Fatal("file should be deleted")
	}
}

// TestOutboxResendIdempotent: the server fails the first request after
// storing the batch, the agent resends the same batch; the server dedups.
func TestOutboxResendIdempotent(t *testing.T) {
	var mu sync.Mutex
	stored := map[int]bool{}
	reqs := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Events []Event }
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()
		reqs++
		last := 0
		for _, e := range body.Events {
			stored[e.Seq] = true
			if e.Seq > last {
				last = e.Seq
			}
		}
		if reqs == 1 {
			w.WriteHeader(502) // stored, but the answer is lost
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "last_seq": last})
	}))
	defer srv.Close()

	a := testAgent(t, srv.URL)
	ob, _ := OpenOutbox(a.P.OutboxDir(), "abc")
	em := NewEmitter(ob)
	em.Accepted()
	em.Log("stdout", "x")
	em.Finish(Finish{Status: "succeeded"})
	a.pump(t.Context(), ob)
	if !ob.Done() {
		t.Fatal("not done")
	}
	mu.Lock()
	defer mu.Unlock()
	if reqs != 2 || len(stored) != 3 {
		t.Fatalf("reqs=%d stored=%v", reqs, stored)
	}
}

func TestRotatingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	r, err := OpenRotating(path, 100, 3)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		fmt.Fprintf(r, "%02d %s\n", i, strings.Repeat("a", 40))
	}
	r.Close()
	for _, suffix := range []string{"", ".1", ".2", ".3"} {
		if _, err := os.Stat(path + suffix); err != nil {
			t.Errorf("missing %s: %v", suffix, err)
		}
	}
	if _, err := os.Stat(path + ".4"); err == nil {
		t.Error("must keep only 3 rotated files")
	}
}

func TestBackoffCap(t *testing.T) {
	b := &Backoff{Base: time.Second, Max: 60 * time.Second}
	var d time.Duration
	for i := 0; i < 20; i++ {
		d = b.Next()
		if d > 60*time.Second {
			t.Fatalf("exceeded cap: %s", d)
		}
	}
	if d < 30*time.Second {
		t.Fatalf("should be near the cap, got %s", d)
	}
	b.Reset()
	if d := b.Next(); d > time.Second {
		t.Fatalf("reset failed: %s", d)
	}
}

func TestConfigPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.json")
	if err := saveConfig(path, &Config{OpsURL: "https://x", AppID: "a", AgentKey: "k"}); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	c, _ := loadConfig(path)
	if c.PollSeconds != 2 || c.HeartbeatSeconds != 60 || c.BusyHeartbeatSeconds != 5 {
		t.Fatalf("defaults: %+v", c)
	}
}

// testAgent builds an agent with fast timings and an enrolled config pointing at url.
func testAgent(t testing.TB, url string) *Agent {
	dir := t.TempDir()
	p := Paths{
		Config: filepath.Join(dir, "etc", "config.json"), StateDir: filepath.Join(dir, "state"),
		PosDir: filepath.Join(dir, "pos"), Log: "", Binary: filepath.Join(dir, "bin", "turbo-agent"),
	}
	os.MkdirAll(p.OutboxDir(), 0o700)
	a := NewAgent(p, NewLogger(testWriter{t}), "0.0.0-test")
	a.FlushInterval = 20 * time.Millisecond
	a.PollOverride = 20 * time.Millisecond
	a.HeartbeatOverride = 100 * time.Millisecond
	a.BusyHeartbeatOverride = 30 * time.Millisecond
	a.BackoffBase = 5 * time.Millisecond
	a.BackoffMax = 40 * time.Millisecond
	a.HealthDelay = 5 * time.Millisecond
	a.NotConfiguredCheck = 20 * time.Millisecond
	a.setConfig(&Config{OpsURL: url, AppID: "nemis", AgentKey: "k-1", HeartbeatSeconds: 60, BusyHeartbeatSeconds: 5, PollSeconds: 2})
	return a
}

type testWriter struct{ t testing.TB }

func (w testWriter) Write(p []byte) (int, error) {
	defer func() { recover() }() // test may have finished
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func TestExecRunnerTimeoutKillsProcessGroup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	var lines []string
	_, err := ExecRunner{}.Run(ctx, CmdSpec{Name: "/bin/sh", Args: []string{"-c", "echo started; sleep 30 & sleep 30; echo never"}},
		func(_, l string) { lines = append(lines, l) })
	if err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("err=%v elapsed=%s", err, time.Since(start))
	}
	if len(lines) != 1 || lines[0] != "started" {
		t.Fatalf("lines %v", lines)
	}
}

func TestExecRunnerAsUserQuoting(t *testing.T) {
	dir := t.TempDir()
	shim := filepath.Join(dir, "su")
	os.WriteFile(shim, []byte("#!/bin/sh\nwhile [ $# -gt 0 ]; do case \"$1\" in -c) shift; exec /bin/sh -c \"$1\";; *) shift;; esac; done\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	var lines []string
	code, err := ExecRunner{}.Run(context.Background(), CmdSpec{Dir: dir, AsUser: "nobody", Name: "pwd", Args: nil},
		func(_, l string) { lines = append(lines, l) })
	if err != nil || code != 0 || len(lines) != 1 || lines[0] != dir {
		t.Fatalf("code=%d err=%v lines=%v", code, err, lines)
	}
	lines = nil
	ExecRunner{}.Run(context.Background(), CmdSpec{Dir: dir, AsUser: "nobody", Name: "echo", Args: []string{"it's", "a b"}},
		func(_, l string) { lines = append(lines, l) })
	if len(lines) != 1 || lines[0] != "it's a b" {
		t.Fatalf("quoting: %v", lines)
	}
}
