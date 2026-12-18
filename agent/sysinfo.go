package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type fileSig struct {
	size  int64
	mtime time.Time
}

func statSig(path string) (fileSig, bool) {
	st, err := os.Stat(path)
	if err != nil {
		return fileSig{}, false
	}
	return fileSig{st.Size(), st.ModTime()}, true
}

// binaryChanged reports whether the installed binary differs from the one
// that was present at start (size or mtime).
func (a *Agent) binaryChanged() bool {
	if !a.binOK {
		return false
	}
	now, ok := statSig(a.P.Binary)
	return ok && (now.size != a.binSig.size || !now.mtime.Equal(a.binSig.mtime))
}

// Status is written to status.json for `turbo-agent status`.
type Status struct {
	LastHeartbeatAt string `json:"last_heartbeat_at,omitempty"`
	LastHeartbeatOK bool   `json:"last_heartbeat_ok"`
	LastError       string `json:"last_error,omitempty"`
	LastCommand     *struct {
		ID         string `json:"id"`
		Type       string `json:"type"`
		Status     string `json:"status"`
		Message    string `json:"message"`
		FinishedAt string `json:"finished_at"`
	} `json:"last_command,omitempty"`
}

var statusMu sync.Mutex

func (a *Agent) updateStatus(fn func(s *Status)) {
	statusMu.Lock()
	defer statusMu.Unlock()
	fn(&a.status)
	if b, err := json.MarshalIndent(a.status, "", "  "); err == nil {
		_ = writeFileAtomic(a.P.StatusFile(), b, 0o644)
	}
}

func (a *Agent) recordCommand(id, typ, status, msg string) {
	a.updateStatus(func(s *Status) {
		s.LastCommand = &struct {
			ID         string `json:"id"`
			Type       string `json:"type"`
			Status     string `json:"status"`
			Message    string `json:"message"`
			FinishedAt string `json:"finished_at"`
		}{id, typ, status, msg, time.Now().UTC().Format(time.RFC3339)}
	})
}

// capture runs a process and returns its trimmed stdout.
func (a *Agent) capture(ctx context.Context, spec CmdSpec) (string, int, error) {
	var out []string
	code, err := a.Runner.Run(ctx, spec, func(stream, line string) {
		if stream == "stdout" {
			out = append(out, line)
		}
	})
	return strings.TrimSpace(strings.Join(out, "\n")), code, err
}

var gitEnv = []string{
	"GIT_TERMINAL_PROMPT=0",
	"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*",
}

func (a *Agent) gitSpec(args ...string) CmdSpec {
	return CmdSpec{Name: "git", Args: append([]string{"-C", a.P.PosDir}, args...), Env: gitEnv}
}

// gitDescribe returns `git describe --tags --always` or "" when unknown.
func (a *Agent) gitDescribe(ctx context.Context) string {
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, code, err := a.capture(c, a.gitSpec("describe", "--tags", "--always"))
	if err != nil || code != 0 {
		return ""
	}
	if i := strings.IndexByte(out, '\n'); i >= 0 {
		out = out[:i]
	}
	return out
}

func (a *Agent) cachedPosVersion(ctx context.Context) string {
	a.mu.Lock()
	v, t, busy := a.posVer, a.posVerT, a.busy
	a.mu.Unlock()
	if (busy && v != "") || (v != "" && time.Since(t) < time.Minute) {
		return v
	}
	nv := a.gitDescribe(ctx)
	a.mu.Lock()
	a.posVer, a.posVerT = nv, time.Now()
	a.mu.Unlock()
	return nv
}

func (a *Agent) mariadbState(ctx context.Context) string {
	for _, tool := range []string{"mariadb-admin", "mysqladmin"} {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, code, err := a.capture(c, CmdSpec{Name: tool, Args: []string{"ping", "--connect-timeout=3"}})
		cancel()
		if err == nil && code == 0 {
			return "up"
		}
	}
	return "down" // also when the tools are missing: state unknown
}

func (a *Agent) diskFreeMB() int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(a.DiskPath, &st); err != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize) / (1024 * 1024)
}

func (a *Agent) uptimeSeconds() int64 {
	b, err := os.ReadFile(a.UptimePath)
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0
	}
	return int64(v)
}

func (a *Agent) buildHeartbeat(ctx context.Context) map[string]any {
	a.mu.Lock()
	busy, id := a.busy, a.busyID
	a.mu.Unlock()
	state := "idle"
	var cur any
	if busy {
		state, cur = "busy", id
	}
	var pos any
	if v := a.cachedPosVersion(ctx); v != "" {
		pos = v
	}
	return map[string]any{
		"agent_version":      a.Version,
		"state":              state,
		"current_command_id": cur,
		"pos_version":        pos,
		"disk_free_mb":       a.diskFreeMB(),
		"mariadb":            a.mariadbState(ctx),
		"uptime_seconds":     a.uptimeSeconds(),
		"backup":             a.backupHeartbeat(),
	}
}

func (a *Agent) sendHeartbeat(ctx context.Context) error {
	st, err := a.call(ctx, http.MethodPost, "/heartbeat", a.buildHeartbeat(ctx), nil)
	now := time.Now().UTC().Format(time.RFC3339)
	if err == nil && st != http.StatusOK {
		err = &httpStatusError{st}
	}
	a.updateStatus(func(s *Status) {
		s.LastHeartbeatOK = err == nil
		if err == nil {
			s.LastHeartbeatAt = now
			s.LastError = ""
		} else {
			s.LastError = err.Error()
		}
	})
	return err
}

type httpStatusError struct{ code int }

func (e *httpStatusError) Error() string { return "HTTP " + strconv.Itoa(e.code) }

func (a *Agent) heartbeatLoop(ctx context.Context) {
	bo := a.newBackoff()
	for ctx.Err() == nil {
		err := a.sendHeartbeat(ctx)
		hb, busyHb, _ := a.intervals()
		a.mu.Lock()
		busy := a.busy
		a.mu.Unlock()
		busy = busy || a.bk.uploading() // 7.8: uploading pieces counts as busy (fast heartbeat)
		wait := hb
		if busy {
			wait = busyHb
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			d := bo.Next()
			a.Log.Warnf("heartbeat failed: %v", err)
			if d > wait {
				wait = d
			}
		} else {
			bo.Reset()
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-a.kick:
			t.Stop()
		case <-t.C:
		}
	}
}
