package main

// Local API for the POS (protocol 9.2): HTTP on a loopback address, Bearer
// auth with a key file the POS (PHP-FPM, group nobody) can read. It only
// forwards requests to the server (9.3); the agent never changes its own
// backup settings from a local call.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	defaultLocalAddr = "127.0.0.1:47200"
	defaultLocalKey  = "/etc/turbo-agent/local.key"
	maxByLen         = 100
)

// lastVerify is the `last_verify` object of GET /backup/head (9.3) and of the local status.
type lastVerify struct {
	At               string   `json:"at"`
	Status           string   `json:"status"`
	MismatchedTables []string `json:"mismatched_tables,omitempty"`
}

// connectedWithin is how recent the last successful server answer must be for
// `connected` (90 s, protocol 9.2).
func (a *Agent) connectedWithin() time.Duration {
	if a.LocalConnectedWithin > 0 {
		return a.LocalConnectedWithin
	}
	return 90 * time.Second
}

// noteLastVerify keeps the newest known verification (by `at`). nil is ignored.
// A value from the server replaces an equal `at` (it knows the result); the
// agent's own placeholder after a verify only replaces an older one.
func (a *Agent) noteLastVerify(v *lastVerify, fromServer bool) {
	if v == nil || v.At == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if cur := a.lastVer; cur != nil {
		ct, e1 := time.Parse(time.RFC3339, cur.At)
		nt, e2 := time.Parse(time.RFC3339, v.At)
		if e1 == nil && e2 == nil && (nt.Before(ct) || (nt.Equal(ct) && !fromServer)) {
			return
		}
	}
	cp := *v
	a.lastVer = &cp
}

// validateLocalAddr accepts only loopback addresses (port 0 = any, for tests).
func validateLocalAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid local address %q: %w", addr, err)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("invalid port in local address %q", addr)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("local address %q is not a loopback address (127.0.0.0/8, ::1 or localhost)", addr)
}

// keyFileInfo tells how the key file ended up.
type keyFileInfo struct {
	Created bool
	Group   string // the group (nobody) when chowned, "" otherwise
	Warning string
}

// localKeyGroup is the group that may read the key (PHP-FPM runs as nobody); tests change it.
var localKeyGroup = "nobody"

// ensureLocalKey returns the key of path, creating it when missing: 32 random
// bytes as hex, owner root, group nobody, mode 0640. Without group nobody (or
// without the right to chown) the file is 0600 and Warning says so.
func ensureLocalKey(path string) (string, keyFileInfo, error) {
	var info keyFileInfo
	if b, err := os.ReadFile(path); err == nil {
		if k := strings.TrimSpace(string(b)); len(k) >= 32 {
			if st, err := os.Stat(path); err == nil && st.Mode().Perm()&0o007 != 0 {
				_ = os.Chmod(path, st.Mode().Perm()&^0o007) // never world readable
			}
			return k, info, nil
		}
	} else if !os.IsNotExist(err) {
		return "", info, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", info, err
	}
	key := hex.EncodeToString(raw)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", info, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-key-*")
	if err != nil {
		return "", info, err
	}
	name := tmp.Name()
	cleanup := func(e error) (string, keyFileInfo, error) {
		tmp.Close()
		os.Remove(name)
		return "", info, e
	}
	if err := tmp.Chmod(0o600); err != nil {
		return cleanup(err)
	}
	if _, err := tmp.WriteString(key + "\n"); err != nil {
		return cleanup(err)
	}
	mode := os.FileMode(0o600)
	if g, err := user.LookupGroup(localKeyGroup); err != nil {
		info.Warning = "group " + localKeyGroup + " not found; " + path + " is 0600 (the POS cannot read it)"
	} else if gid, err := strconv.Atoi(g.Gid); err != nil {
		info.Warning = "group " + localKeyGroup + " has a non-numeric id; " + path + " is 0600"
	} else if err := os.Chown(name, 0, gid); err != nil {
		info.Warning = "cannot chown " + path + " to root:" + localKeyGroup + " (" + err.Error() + "); it is 0600"
	} else {
		mode, info.Group = 0o640, localKeyGroup
	}
	if err := tmp.Chmod(mode); err != nil {
		return cleanup(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return "", info, err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return "", info, err
	}
	info.Created = true
	return key, info, nil
}

type localAPI struct {
	a    *Agent
	keyH [sha256.Size]byte
}

func newLocalAPI(a *Agent, key string) *localAPI {
	return &localAPI{a: a, keyH: sha256.Sum256([]byte(key))}
}

// authorized compares the Bearer token in constant time (hashes have equal length).
func (l *localAPI) authorized(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	const p = "Bearer "
	if len(h) <= len(p) || !strings.EqualFold(h[:len(p)], p) {
		return false
	}
	got := sha256.Sum256([]byte(strings.TrimSpace(h[len(p):])))
	return subtle.ConstantTimeCompare(got[:], l.keyH[:]) == 1
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (l *localAPI) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /local/v1/status", l.status)
	mux.HandleFunc("POST /local/v1/backup/{action}", l.forward)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !l.authorized(r) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="turbo-agent"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (l *localAPI) status(w http.ResponseWriter, r *http.Request) {
	a := l.a
	// The comparison result is only known on the server: while the last check is
	// unknown or still waiting for the shadow, ask the head (read only, at most every 15 s).
	a.mu.Lock()
	refresh := (a.lastVer == nil || a.lastVer.Status == "waiting_shadow") && time.Since(a.lastVerPoll) > 15*time.Second && a.cfg != nil
	if refresh {
		a.lastVerPoll = time.Now()
	}
	a.mu.Unlock()
	if refresh {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		_, _ = a.fetchHead(ctx) // notes last_verify; errors only mean the old value stays
		cancel()
	}
	a.mu.Lock()
	connected := !a.lastContact.IsZero() && time.Since(a.lastContact) < a.connectedWithin()
	server := ""
	if a.cfg != nil {
		server = a.cfg.OpsURL
	}
	var lv any
	if a.lastVer != nil {
		cp := *a.lastVer
		lv = cp
	}
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"agent_version": a.Version,
		"connected":     connected,
		"server_url":    server,
		"backup":        a.backupHeartbeat(),
		"last_verify":   lv,
	})
}

var localActions = map[string]bool{"enable": true, "disable": true, "now": true, "verify": true}

func (l *localAPI) forward(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if !localActions[action] {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown_action"})
		return
	}
	var in struct {
		Interval json.RawMessage `json:"interval_minutes"`
		By       *string         `json:"by"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_body"})
		return
	}
	if s := strings.TrimSpace(string(raw)); s != "" && s != "null" {
		if err := json.Unmarshal(raw, &in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
			return
		}
	}
	req := map[string]any{"action": action}
	if action == "enable" {
		var iv any = 30
		if s := strings.TrimSpace(string(in.Interval)); s != "" && s != "null" {
			var v any
			if json.Unmarshal(in.Interval, &v) != nil {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "invalid_interval"})
				return
			}
			iv = v
		}
		req["interval_minutes"] = iv
	}
	if in.By != nil {
		by := strings.TrimSpace(*in.By)
		if rs := []rune(by); len(rs) > maxByLen {
			by = string(rs[:maxByLen])
		}
		if by != "" {
			req["by"] = by
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	st, body, err := l.a.callRaw(ctx, http.MethodPost, "/backup/requests", req)
	if err != nil {
		l.a.Log.Warnf("local api: forwarding %s failed: %v", action, err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "server_unreachable"})
		return
	}
	var obj map[string]json.RawMessage
	isObj := json.Unmarshal(body, &obj) == nil && obj != nil
	switch {
	case st == http.StatusCreated || st == http.StatusAccepted || st == http.StatusOK:
		if id, ok := obj["command_id"]; ok && isObj {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"command_id":` + string(id) + "}\n"))
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "bad_server_answer"})
	case st == http.StatusUnauthorized || st == http.StatusForbidden:
		// would be mistaken for a wrong local key
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "server_rejected_agent", "status": st})
	case isObj:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(st)
		_, _ = w.Write(append(body, '\n'))
	default:
		writeJSON(w, st, map[string]any{"error": "server_error", "status": st})
	}
}

var errLocalDisabled = errors.New("local API disabled")

// startLocalAPI binds the listener and serves until ctx ends. An empty address
// disables the API. Failures are returned (the caller logs them; the agent
// keeps working without the local API).
func (a *Agent) startLocalAPI(ctx context.Context) error {
	addr := a.P.LocalAddr
	if addr == "" {
		return errLocalDisabled
	}
	if err := validateLocalAddr(addr); err != nil {
		return err
	}
	keyPath := a.P.LocalKey
	if keyPath == "" {
		keyPath = defaultLocalKey
	}
	key, info, err := ensureLocalKey(keyPath)
	if err != nil {
		return fmt.Errorf("local key %s: %w", keyPath, err)
	}
	if info.Created {
		a.Log.Infof("local api: created %s", keyPath)
	}
	if info.Warning != "" {
		a.Log.Warnf("local api: %s", info.Warning)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.localBound = ln.Addr().String()
	a.mu.Unlock()
	srv := &http.Server{
		Handler:           newLocalAPI(a, key).handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      40 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	a.Log.Infof("local api listening on %s", ln.Addr())
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		sc, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sc)
		close(done)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-done
	return nil
}
