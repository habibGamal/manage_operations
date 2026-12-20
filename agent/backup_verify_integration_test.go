package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fakeVerifySchema = "C\torders\tid\tint\nC\torders\tblob_col\tblob\nC\titems\tid\tint\n"

func newVerifyEnv(t *testing.T, tune func(a *Agent)) *bkEnv {
	var db *fakeDB
	e := newBkEnv(t, func(a *Agent) {
		if tune != nil {
			tune(a)
		}
	})
	db = e.db
	os.WriteFile(filepath.Join(db.dir, "verify_schema"), []byte(fakeVerifySchema), 0o644)
	return e
}

func TestVerifyCommandProducesPayloadAndPiece(t *testing.T) {
	e := newVerifyEnv(t, nil)
	e.enableAndActivate("ep-v", 30)
	before := len(e.ops.bk.stored())
	first := e.waitFirstFile()
	e.db.insert(3)

	f := e.mustSucceed("verify-1", "backup.verify", `{}`)
	v, ok := f.Data["verify"].(map[string]any)
	if !ok {
		t.Fatalf("finished data has no verify object: %+v", f.Data)
	}
	snap := e.db.current()
	if v["snapshot_file"] != snap || snap == first {
		t.Fatalf("snapshot_file %v, current %s, first %s", v["snapshot_file"], snap, first)
	}
	if v["taken_at"] != "2026-12-19T00:00:04Z" {
		t.Errorf("taken_at %v", v["taken_at"])
	}
	if _, ok := v["duration_ms"].(float64); !ok {
		t.Errorf("duration_ms %v", v["duration_ms"])
	}
	tabs := v["tables"].(map[string]any)
	orders := tabs["orders"].(map[string]any)
	items := tabs["items"].(map[string]any)
	if len(tabs) != 2 || items["rows"] != float64(3) || items["crc"] != float64(1000) || orders["rows"] != float64(4) || orders["crc"] != float64(1001) {
		t.Fatalf("tables: %+v", tabs)
	}
	// the single session script
	b, _ := os.ReadFile(filepath.Join(e.db.dir, "verify-script.sql"))
	script := string(b)
	for _, want := range []string{"FLUSH TABLES WITH READ LOCK", "START TRANSACTION WITH CONSISTENT SNAPSHOT", "FLUSH BINARY LOGS", "SHOW MASTER STATUS", "UNLOCK TABLES", "FROM `turbo_db`.`orders`", "HEX(`blob_col`)", "COMMIT"} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q", want)
		}
	}
	// the file closed by the verify's FLUSH becomes a piece at once
	p := e.waitStored(before + 1)
	if p[before].file != first {
		t.Errorf("piece file %s, want %s", p[before].file, first)
	}
	checkPieces(t, p)
	// nothing else ran during the snapshot: the interval FLUSH did not repeat
	if n := e.db.count("FLUSH BINARY LOGS"); n > 2 {
		t.Errorf("FLUSH BINARY LOGS statements: %d", n)
	}
}

func TestVerifyCommandFailures(t *testing.T) {
	e := newVerifyEnv(t, nil)
	f := e.cmd("v-off", "backup.verify", `{}`)
	if f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "disabled") {
		t.Fatalf("disabled: %+v", f.Data)
	}
	e.enableAndActivate("ep-vf", 30)

	e.db.flag("verify_fail", true)
	f = e.cmd("v-fail", "backup.verify", `{}`)
	if f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "Access denied") || f.Data["verify"] != nil {
		t.Fatalf("script error: %+v", f.Data)
	}
	e.db.flag("verify_fail", false)

	e.db.flag("verify_schema_changed", true)
	f = e.cmd("v-changed", "backup.verify", `{}`)
	if f.Data["status"] != "failed" || !strings.Contains(f.Data["message"].(string), "structure changed") || f.Data["verify"] != nil {
		t.Fatalf("changed: %+v", f.Data)
	}
	e.db.flag("verify_schema_changed", false)
	e.mustSucceed("v-ok", "backup.verify", `{}`)
}

// ---- local API ----

type localEnv struct {
	*bkEnv
	base, key string
}

func newLocalEnv(t *testing.T, tune func(a *Agent)) *localEnv {
	keyPath := filepath.Join(t.TempDir(), "local.key")
	e := newVerifyEnv(t, func(a *Agent) {
		a.P.LocalAddr = "127.0.0.1:0"
		a.P.LocalKey = keyPath
		if tune != nil {
			tune(a)
		}
	})
	l := &localEnv{bkEnv: e}
	deadline := time.Now().Add(10 * time.Second)
	for l.base == "" {
		e.a.mu.Lock()
		if e.a.localBound != "" {
			l.base = "http://" + e.a.localBound
		}
		e.a.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("local API did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	b, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	l.key = strings.TrimSpace(string(b))
	return l
}

func (l *localEnv) do(method, path, body, key string) (int, map[string]any) {
	l.t.Helper()
	req, _ := http.NewRequest(method, l.base+path, bytes.NewReader([]byte(body)))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		l.t.Fatalf("%s %s: HTTP %d, not JSON: %q", method, path, resp.StatusCode, data)
	}
	return resp.StatusCode, m
}

func (l *localEnv) reqs() []map[string]any {
	l.ops.bk.mu.Lock()
	defer l.ops.bk.mu.Unlock()
	return append([]map[string]any(nil), l.ops.bk.reqs...)
}

func TestLocalAPIForwardsToServer(t *testing.T) {
	l := newLocalEnv(t, nil)

	if st, m := l.do("GET", "/local/v1/status", "", ""); st != 401 || m["error"] != "unauthorized" {
		t.Fatalf("no key: %d %v", st, m)
	}
	if st, _ := l.do("POST", "/local/v1/backup/now", "{}", "wrong"); st != 401 {
		t.Fatalf("wrong key: %d", st)
	}
	if n := len(l.reqs()); n != 0 {
		t.Fatalf("unauthorized calls were forwarded: %d", n)
	}

	st, m := l.do("POST", "/local/v1/backup/enable", `{"interval_minutes": 45, "by": "  Ahmed  "}`, l.key)
	if st != 202 || m["command_id"] != "cmd-1" {
		t.Fatalf("enable: %d %v", st, m)
	}
	l.do("POST", "/local/v1/backup/enable", ``, l.key)
	l.do("POST", "/local/v1/backup/disable", `{}`, l.key)
	l.do("POST", "/local/v1/backup/now", `{"by":"Mona"}`, l.key)
	st, m = l.do("POST", "/local/v1/backup/verify", `{"by":"`+strings.Repeat("x", 300)+`"}`, l.key)
	if st != 202 || m["command_id"] != "cmd-5" {
		t.Fatalf("verify: %d %v", st, m)
	}
	r := l.reqs()
	if len(r) != 5 {
		t.Fatalf("forwarded %d", len(r))
	}
	if r[0]["action"] != "enable" || r[0]["interval_minutes"] != float64(45) || r[0]["by"] != "Ahmed" {
		t.Errorf("enable body: %v", r[0])
	}
	if r[1]["interval_minutes"] != float64(30) || r[1]["by"] != nil {
		t.Errorf("enable default: %v", r[1])
	}
	if r[2]["action"] != "disable" || r[2]["interval_minutes"] != nil {
		t.Errorf("disable body: %v", r[2])
	}
	if r[3]["action"] != "now" || r[3]["by"] != "Mona" {
		t.Errorf("now body: %v", r[3])
	}
	if by, _ := r[4]["by"].(string); len(by) != maxByLen {
		t.Errorf("by is cut to %d chars, got %d", maxByLen, len(by))
	}

	// server refusals are relayed as given
	l.ops.bk.set(func(s *fakeBackup) { s.reqStatus, s.reqBody = 409, `{"error":"busy"}` })
	if st, m := l.do("POST", "/local/v1/backup/now", `{}`, l.key); st != 409 || m["error"] != "busy" {
		t.Fatalf("busy: %d %v", st, m)
	}
	l.ops.bk.set(func(s *fakeBackup) {
		s.reqStatus, s.reqBody = 422, `{"error":"invalid","errors":{"interval_minutes":["x"]}}`
	})
	if st, m := l.do("POST", "/local/v1/backup/enable", `{"interval_minutes": 1}`, l.key); st != 422 || m["error"] != "invalid" || m["errors"] == nil {
		t.Fatalf("422: %d %v", st, m)
	}
	l.ops.bk.set(func(s *fakeBackup) { s.reqStatus, s.reqBody = 500, `<html>oops</html>` })
	if st, m := l.do("POST", "/local/v1/backup/now", `{}`, l.key); st != 500 || m["error"] != "server_error" {
		t.Fatalf("500: %d %v", st, m)
	}
	if st, _ := l.do("POST", "/local/v1/backup/enable", `{"interval_minutes": [1]`, l.key); st != 400 {
		t.Fatalf("bad json: %d", st)
	}
}

func TestLocalAPIStatusAndLastVerify(t *testing.T) {
	l := newLocalEnv(t, func(a *Agent) { a.LocalConnectedWithin = 400 * time.Millisecond })
	deadline := time.Now().Add(10 * time.Second)
	var m map[string]any
	for {
		_, m = l.do("GET", "/local/v1/status", "", l.key)
		if m["connected"] == true {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never connected: %v", m)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if m["agent_version"] != "0.0.0-test" || m["server_url"] != l.ops.srv.URL || m["last_verify"] != nil {
		t.Fatalf("status: %v", m)
	}
	bk, ok := m["backup"].(map[string]any)
	if !ok || bk["state"] != "off" || bk["enabled"] != false {
		t.Fatalf("backup object: %v", m["backup"])
	}

	// a verify run remembers itself (placeholder) ...
	l.enableAndActivate("ep-lv", 30)
	l.mustSucceed("v-lv", "backup.verify", `{}`)
	waitLV := func(want string) map[string]any {
		t.Helper()
		end := time.Now().Add(10 * time.Second)
		for {
			_, m := l.do("GET", "/local/v1/status", "", l.key)
			if lv, ok := m["last_verify"].(map[string]any); ok && lv["status"] == want {
				return lv
			}
			if time.Now().After(end) {
				t.Fatalf("last_verify never became %s: %v", want, m["last_verify"])
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if lv := waitLV("waiting_shadow"); lv["at"] != "2026-12-19T00:00:04Z" {
		t.Fatalf("%v", lv)
	}
	// ... the head (read by every cycle) brings the server's result for the same snapshot ...
	l.ops.bk.set(func(s *fakeBackup) {
		s.lastVerify = map[string]any{"at": "2026-12-19T00:00:04Z", "status": "mismatch", "mismatched_tables": []string{"orders"}}
	})
	l.mustSucceed("now-1", "backup.now", "")
	lv := waitLV("mismatch")
	if lv["mismatched_tables"].([]any)[0] != "orders" {
		t.Fatalf("%v", lv)
	}
	// ... an older server value does not replace it, a newer one does, null keeps it
	l.ops.bk.set(func(s *fakeBackup) { s.lastVerify = map[string]any{"at": "2026-12-18T00:00:04Z", "status": "match"} })
	l.mustSucceed("now-2", "backup.now", "")
	waitLV("mismatch")
	l.ops.bk.set(func(s *fakeBackup) { s.lastVerify = nil })
	l.mustSucceed("now-3", "backup.now", "")
	waitLV("mismatch")
	l.ops.bk.set(func(s *fakeBackup) { s.lastVerify = map[string]any{"at": "2026-12-20T00:00:09Z", "status": "match"} })
	l.mustSucceed("now-4", "backup.now", "")
	if lv = waitLV("match"); lv["at"] != "2026-12-20T00:00:09Z" {
		t.Fatalf("%v", lv)
	}

	// `connected` goes false when the server stops answering
	l.ops.srv.CloseClientConnections()
	l.ops.srv.Close()
	end := time.Now().Add(10 * time.Second)
	for {
		_, m = l.do("GET", "/local/v1/status", "", l.key)
		if m["connected"] == false {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("still connected: %v", m)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestLocalAPIServerUnreachable(t *testing.T) {
	l := newLocalEnv(t, nil)
	l.ops.srv.CloseClientConnections()
	l.ops.srv.Close()
	st, m := l.do("POST", "/local/v1/backup/now", `{}`, l.key)
	if st != 503 || m["error"] != "server_unreachable" {
		t.Fatalf("%d %v", st, m)
	}
}

func TestLocalAPIRefusesNonLoopback(t *testing.T) {
	a := testAgent(t, "http://127.0.0.1:1")
	a.P.LocalAddr = "0.0.0.0:47200"
	a.P.LocalKey = filepath.Join(t.TempDir(), "k")
	if err := a.startLocalAPI(t.Context()); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Stat(a.P.LocalKey); err == nil {
		t.Error("the key file must not be created for a refused address")
	}
	var out bytes.Buffer
	if code := realMain([]string{"run", "--local-addr", "0.0.0.0:1"}, &out, &out); code != 2 || !strings.Contains(out.String(), "loopback") {
		t.Fatalf("realMain: %d %q", code, out.String())
	}
}
