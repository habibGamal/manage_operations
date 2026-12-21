package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	mrand "math/rand"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

var errNotConfigured = errors.New("MANAGE_OPERATIONS_URL, APP_ID or MANAGEMENT_SECRET_KEY missing")

// enrollError is a non-200 answer to /enroll.
type enrollError struct {
	Status int
	Code   string
}

func (e *enrollError) Error() string {
	return fmt.Sprintf("enrollment refused: HTTP %d %s", e.Status, e.Code)
}

// enrollSignature = hex(HMAC-SHA256(secret, app_id "\n" timestamp "\n" nonce)).
func enrollSignature(secret, appID string, ts int64, nonce string) string {
	m := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(m, "%s\n%d\n%s", appID, ts, nonce)
	return hex.EncodeToString(m.Sum(nil))
}

func newNonce() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		n, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
		return fmt.Sprintf("%016x", n)
	}
	return hex.EncodeToString(b)
}

// Backoff is exponential with jitter, capped.
type Backoff struct {
	Base, Max time.Duration
	cur       time.Duration
}

func (b *Backoff) Next() time.Duration {
	if b.cur == 0 {
		b.cur = b.Base
	} else if b.cur *= 2; b.cur > b.Max {
		b.cur = b.Max
	}
	// jitter in [cur/2, cur]
	half := b.cur / 2
	if half <= 0 {
		return b.cur
	}
	return half + time.Duration(mrand.Int63n(int64(half)+1))
}

func (b *Backoff) Reset() { b.cur = 0 }

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Agent is the service.
type Agent struct {
	P       Paths
	Log     *Logger
	Version string
	Runner  Runner
	HTTP    *http.Client

	// Tunables (tests override these).
	FlushInterval         time.Duration
	PollOverride          time.Duration
	HeartbeatOverride     time.Duration
	BusyHeartbeatOverride time.Duration
	DeployTimeout         time.Duration
	HealthAttempts        int
	HealthDelay           time.Duration
	RunAsUser             string
	DiskPath              string
	UptimePath            string
	BackoffBase           time.Duration
	BackoffMax            time.Duration
	NotConfiguredWarn     time.Duration
	NotConfiguredCheck    time.Duration

	// Backup tunables (protocol section 7).
	BackupTick           time.Duration // scheduler wake-up
	BackupRecheck        time.Duration // retry delay while needs_restart / disabled / permanent errors
	BackupInfoEvery      time.Duration // refresh of the cached binlog state between cycles
	BackupStepTimeout    time.Duration // lock wait and cycle budget of deploy's backup step (120 s)
	BackupNowTimeout     time.Duration // budget of backup.now
	UploadTimeout        time.Duration // one piece upload
	DBVerifyTimeout      time.Duration // wait for MariaDB after the restart
	DBVerifyDelay        time.Duration
	IntervalOverride     time.Duration // tests: replaces interval_minutes
	FullChunkSize        int64         // 8 MiB unless a test sets it
	FullOff              bool          // tests: never start a full copy by schedule
	FullMaxFails         int           // consecutive upload failures before a copy waits for the scheduler
	FullStartWait        time.Duration // how long backup.full_now waits for the dump
	RestoreTimeout       time.Duration // whole backup.restore
	RestoreDLFails       int           // consecutive download failures before backup.restore gives up
	LocalConnectedWithin time.Duration // tests; 0 = 90 s
	VerifyTimeout        time.Duration // whole backup.verify script (9.1); 0 = 30 min
	UploadHTTP           *http.Client  // tests; default has no overall timeout
	bk                   *backupState

	mu      sync.Mutex
	cfg     *Config
	pub     ed25519.PublicKey
	seen    *SeenStore
	busy    bool
	busyID  string
	kick    chan struct{}
	binSig  fileSig
	binOK   bool
	status  Status
	posVer  string
	posVerT time.Time

	// local API (protocol 9.2); guarded by mu
	lastContact time.Time // last successful (2xx) answer of the server
	lastVer     *lastVerify
	lastVerPoll time.Time // last time the local status asked the server for last_verify
	localBound  string    // address the local API listens on (tests)
}

func NewAgent(p Paths, log *Logger, version string) *Agent {
	return &Agent{
		P: p, Log: log, Version: version,
		Runner:             ExecRunner{},
		HTTP:               &http.Client{Timeout: 30 * time.Second},
		FlushInterval:      time.Second,
		DeployTimeout:      30 * time.Minute,
		HealthAttempts:     3,
		HealthDelay:        3 * time.Second,
		RunAsUser:          "nobody",
		DiskPath:           "/",
		UptimePath:         "/proc/uptime",
		BackoffBase:        time.Second,
		BackoffMax:         60 * time.Second,
		NotConfiguredWarn:  10 * time.Minute,
		NotConfiguredCheck: 30 * time.Second,
		BackupTick:         5 * time.Second,
		BackupRecheck:      time.Minute,
		BackupInfoEvery:    5 * time.Minute,
		BackupStepTimeout:  120 * time.Second,
		BackupNowTimeout:   5 * time.Minute,
		UploadTimeout:      15 * time.Minute,
		DBVerifyTimeout:    90 * time.Second,
		DBVerifyDelay:      2 * time.Second,
		FullMaxFails:       30,
		FullStartWait:      30 * time.Minute,
		RestoreTimeout:     3 * time.Hour,
		RestoreDLFails:     30,
		bk:                 newBackupState(),
		kick:               make(chan struct{}, 1),
	}
}

func (a *Agent) newBackoff() *Backoff { return &Backoff{Base: a.BackoffBase, Max: a.BackoffMax} }

// ---- enrollment / HTTP ----

func (a *Agent) setConfig(c *Config) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg = c
	a.pub = nil
	if raw, err := base64.StdEncoding.DecodeString(c.CommandPublicKey); err == nil && len(raw) == ed25519.PublicKeySize {
		a.pub = ed25519.PublicKey(raw)
	}
}

func (a *Agent) agentKey() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg == nil {
		return ""
	}
	return a.cfg.AgentKey
}

func (a *Agent) baseURL() string {
	if a.cfg == nil {
		return ""
	}
	return strings.TrimRight(a.cfg.OpsURL, "/") + "/api/agent/v1"
}

// enroll performs the contract's enrollment using the POS .env.
func (a *Agent) enroll(ctx context.Context) error {
	env, _ := readEnvFile(a.P.EnvFile())
	opsURL, appID, secret := env["MANAGE_OPERATIONS_URL"], env["APP_ID"], env["MANAGEMENT_SECRET_KEY"]
	a.mu.Lock()
	if a.cfg != nil {
		if opsURL == "" {
			opsURL = a.cfg.OpsURL
		}
		if appID == "" {
			appID = a.cfg.AppID
		}
	}
	a.mu.Unlock()
	if opsURL == "" || appID == "" || secret == "" {
		return errNotConfigured
	}
	if u, err := url.Parse(opsURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("invalid MANAGE_OPERATIONS_URL %q", opsURL)
	}
	host, _ := os.Hostname()
	ts := time.Now().Unix()
	nonce := newNonce()
	body := map[string]any{
		"app_id": appID, "timestamp": ts, "nonce": nonce,
		"signature": enrollSignature(secret, appID, ts, nonce),
		"hostname":  host, "agent_version": a.Version,
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(opsURL, "/")+"/api/agent/v1/enroll", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Agent-Version", a.Version)
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		return &enrollError{Status: resp.StatusCode, Code: e.Error}
	}
	var r struct {
		AgentKey string `json:"agent_key"`
		Instance struct {
			AppID   string `json:"app_id"`
			AppName string `json:"app_name"`
		} `json:"instance"`
		CommandPublicKey     string `json:"command_public_key"`
		HeartbeatSeconds     int    `json:"heartbeat_seconds"`
		BusyHeartbeatSeconds int    `json:"busy_heartbeat_seconds"`
		PollSeconds          int    `json:"poll_seconds"`
	}
	if err := json.Unmarshal(data, &r); err != nil || r.AgentKey == "" || r.CommandPublicKey == "" {
		return errors.New("enrollment answer is missing agent_key or command_public_key")
	}
	cfg := &Config{
		OpsURL: strings.TrimRight(opsURL, "/"), AppID: appID, AppName: r.Instance.AppName,
		AgentKey: r.AgentKey, CommandPublicKey: r.CommandPublicKey,
		HeartbeatSeconds: r.HeartbeatSeconds, BusyHeartbeatSeconds: r.BusyHeartbeatSeconds, PollSeconds: r.PollSeconds,
		EnrolledAt: time.Now().UTC().Format(time.RFC3339),
	}
	cfg.withDefaults()
	if err := saveConfig(a.P.Config, cfg); err != nil {
		return fmt.Errorf("cannot save config: %w", err)
	}
	a.setConfig(cfg)
	return nil
}

// reenroll is used on 401; failedKey avoids concurrent double enrollment.
func (a *Agent) reenroll(ctx context.Context, failedKey string) error {
	if a.agentKey() != failedKey {
		return nil // somebody else already refreshed the key
	}
	a.Log.Warnf("server answered 401, re-enrolling")
	return a.enroll(ctx)
}

// ensureEnrolled blocks until the agent has credentials (or ctx ends).
func (a *Agent) ensureEnrolled(ctx context.Context) error {
	if c, err := loadConfig(a.P.Config); err == nil && c.AgentKey != "" && c.OpsURL != "" && c.AppID != "" {
		a.setConfig(c)
		a.Log.Infof("enrolled as %s (%s), server %s", c.AppID, c.AppName, c.OpsURL)
		return nil
	}
	bo := a.newBackoff()
	var lastWarn time.Time
	for ctx.Err() == nil {
		err := a.enroll(ctx)
		if err == nil {
			a.Log.Infof("enrolled as %s (%s)", a.cfg.AppID, a.cfg.AppName)
			return nil
		}
		if errors.Is(err, errNotConfigured) {
			if lastWarn.IsZero() || time.Since(lastWarn) >= a.NotConfiguredWarn {
				a.Log.Warnf("not enrolled: %v in %s; staying idle", err, a.P.EnvFile())
				lastWarn = time.Now()
			}
			sleepCtx(ctx, a.NotConfiguredCheck)
			continue
		}
		d := bo.Next()
		a.Log.Warnf("enrollment failed: %v (retry in %s)", err, d.Round(time.Millisecond))
		sleepCtx(ctx, d)
	}
	return ctx.Err()
}

// rawRequest does one authenticated JSON request and returns the status and body.
func (a *Agent) rawRequest(ctx context.Context, method, path string, in any) (int, []byte, error) {
	a.mu.Lock()
	base, key := a.baseURL(), ""
	if a.cfg != nil {
		key = a.cfg.AgentKey
	}
	a.mu.Unlock()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Agent-Version", a.Version)
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		a.mu.Lock()
		a.lastContact = time.Now()
		a.mu.Unlock()
	}
	return resp.StatusCode, data, nil
}

// request does one authenticated JSON request. out is decoded on HTTP 200.
func (a *Agent) request(ctx context.Context, method, path string, in, out any) (int, error) {
	st, data, err := a.rawRequest(ctx, method, path, in)
	if err != nil {
		return 0, err
	}
	if st == http.StatusOK && out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return st, fmt.Errorf("bad JSON from server: %w", err)
		}
	}
	return st, nil
}

// call is request plus re-enroll-and-retry on 401.
func (a *Agent) call(ctx context.Context, method, path string, in, out any) (int, error) {
	key := a.agentKey()
	st, err := a.request(ctx, method, path, in, out)
	if err != nil || st != http.StatusUnauthorized {
		return st, err
	}
	if err := a.reenroll(ctx, key); err != nil {
		return st, err
	}
	return a.request(ctx, method, path, in, out)
}

// callRaw is rawRequest plus re-enroll-and-retry on 401.
func (a *Agent) callRaw(ctx context.Context, method, path string, in any) (int, []byte, error) {
	key := a.agentKey()
	st, data, err := a.rawRequest(ctx, method, path, in)
	if err != nil || st != http.StatusUnauthorized {
		return st, data, err
	}
	if err := a.reenroll(ctx, key); err != nil {
		return st, data, err
	}
	return a.rawRequest(ctx, method, path, in)
}

// ---- main loop ----

func (a *Agent) intervals() (hb, busyHb, poll time.Duration) {
	a.mu.Lock()
	c := a.cfg
	a.mu.Unlock()
	hb = time.Duration(c.HeartbeatSeconds) * time.Second
	busyHb = time.Duration(c.BusyHeartbeatSeconds) * time.Second
	poll = time.Duration(c.PollSeconds) * time.Second
	if a.HeartbeatOverride > 0 {
		hb = a.HeartbeatOverride
	}
	if a.BusyHeartbeatOverride > 0 {
		busyHb = a.BusyHeartbeatOverride
	}
	if a.PollOverride > 0 {
		poll = a.PollOverride
	}
	return
}

// Run is the service loop. It returns nil when ctx is cancelled or when the
// agent binary changed on disk (so the supervisor restarts it).
func (a *Agent) Run(ctx context.Context) error {
	for _, d := range []string{a.P.StateDir, a.P.OutboxDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("cannot create %s: %w", d, err)
		}
	}
	a.seen = LoadSeen(a.P.SeenFile())
	a.binSig, a.binOK = statSig(a.P.Binary)
	a.Log.Infof("turbo-agent %s starting (pos=%s state=%s)", a.Version, a.P.PosDir, a.P.StateDir)

	if err := a.ensureEnrolled(ctx); err != nil {
		return nil
	}
	ctx, stopBg := context.WithCancel(ctx)
	var bg sync.WaitGroup
	defer func() { stopBg(); bg.Wait(); a.bk.fullWG.Wait() }()
	a.backupInit(ctx)
	bg.Add(3)
	go func() {
		defer bg.Done()
		if err := a.startLocalAPI(ctx); err != nil && !errors.Is(err, errLocalDisabled) {
			a.Log.Errorf("local api not started: %v", err)
		}
	}()
	go func() { defer bg.Done(); a.heartbeatLoop(ctx) }()
	go func() { defer bg.Done(); a.backupLoop(ctx) }()
	a.recoverOutboxes(ctx)
	a.releaseStaleHold()

	bo := a.newBackoff()
	for ctx.Err() == nil {
		env, err := a.fetchNext(ctx)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			d := bo.Next()
			a.Log.Warnf("polling failed: %v (retry in %s)", err, d.Round(time.Millisecond))
			sleepCtx(ctx, d)
			continue
		}
		bo.Reset()
		if env == nil {
			_, _, poll := a.intervals()
			sleepCtx(ctx, poll)
			continue
		}
		a.handleEnvelope(ctx, *env)
		if a.binaryChanged() {
			a.Log.Infof("agent binary changed on disk, exiting for restart")
			return nil
		}
	}
	a.Log.Infof("shutting down")
	return nil
}

func (a *Agent) fetchNext(ctx context.Context) (*Envelope, error) {
	var env Envelope
	st, err := a.call(ctx, http.MethodGet, "/commands/next", nil, &env)
	if err != nil {
		return nil, err
	}
	switch {
	case st == http.StatusNoContent:
		return nil, nil
	case st == http.StatusOK:
		return &env, nil
	default:
		return nil, fmt.Errorf("GET /commands/next: HTTP %d", st)
	}
}

var safeID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

func (a *Agent) handleEnvelope(ctx context.Context, env Envelope) {
	a.mu.Lock()
	pub, appID := a.pub, a.cfg.AppID
	a.mu.Unlock()
	cmd, rej := VerifyEnvelope(env, pub, appID, time.Now(), a.seen)
	if rej != nil {
		a.Log.Warnf("rejecting command %q: %s", rej.CommandID, rej.Reason)
		a.reportRejected(ctx, rej)
		return
	}
	if err := a.seen.Add(cmd.ID); err != nil {
		a.Log.Errorf("cannot persist seen ids: %v", err)
	}
	a.execute(ctx, cmd)
}

func (a *Agent) reportRejected(ctx context.Context, rej *RejectError) {
	if !safeID.MatchString(rej.CommandID) {
		a.Log.Warnf("rejected command has no usable id; cannot report it")
		return
	}
	ob, err := OpenOutbox(a.P.OutboxDir(), rej.CommandID)
	if err != nil {
		a.Log.Errorf("outbox: %v", err)
		return
	}
	em := NewEmitter(ob)
	em.Log("agent", "rejected: "+rej.Reason)
	em.Finish(Finish{Status: "rejected", ExitCode: 0, Message: rej.Reason})
	a.pump(ctx, ob)
	ob.Close()
	a.recordCommand(rej.CommandID, "", "rejected", rej.Reason)
}

func (a *Agent) setBusy(id string) {
	a.mu.Lock()
	a.busy, a.busyID = id != "", id
	a.mu.Unlock()
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

func (a *Agent) execute(ctx context.Context, cmd *Command) {
	if !safeID.MatchString(cmd.ID) {
		a.reportRejected(ctx, &RejectError{CommandID: cmd.ID, Reason: "unsafe command id"})
		return
	}
	ob, err := OpenOutbox(a.P.OutboxDir(), cmd.ID)
	if err != nil {
		a.Log.Errorf("cannot open outbox for %s: %v", cmd.ID, err)
		return
	}
	a.setBusy(cmd.ID)
	defer a.setBusy("")
	a.Log.Infof("command %s (%s) accepted", cmd.ID, cmd.Type)
	em := NewEmitter(ob)
	em.Accepted()
	pumpDone := make(chan struct{})
	go func() { a.pump(ctx, ob); close(pumpDone) }()

	var f Finish
	switch cmd.Type {
	case "ping":
		em.Log("stdout", "pong")
		f = Finish{Status: "succeeded"}
	case "deploy":
		f = a.runDeploy(ctx, em)
	default:
		if isBackupCommand(cmd.Type) {
			f = a.runBackupCommand(ctx, cmd, em)
		} else {
			f = Finish{Status: "failed", ExitCode: 1, Message: "unhandled command type " + cmd.Type}
		}
	}
	em.Finish(f)
	<-pumpDone
	if cmd.Type == "backup.restore" && ob.Done() {
		a.releaseHold(cmd.ID) // the server stored the finished event: uploads may start (8.8)
	}
	ob.Close()
	a.Log.Infof("command %s (%s) finished: %s %s", cmd.ID, cmd.Type, f.Status, f.Message)
	a.recordCommand(cmd.ID, cmd.Type, f.Status, f.Message)
}

// recoverOutboxes sends leftover outbox files from a previous run before polling.
func (a *Agent) recoverOutboxes(ctx context.Context) {
	for _, id := range leftoverOutboxes(a.P.OutboxDir()) {
		if ctx.Err() != nil {
			return
		}
		ob, err := OpenOutbox(a.P.OutboxDir(), id)
		if err != nil {
			continue
		}
		if len(ob.Pending(1)) == 0 {
			ob.Abandon()
			continue
		}
		if !ob.HasFinished() {
			em := NewEmitter(ob)
			em.Log("agent", "agent restarted while the command was running")
			em.Finish(Finish{Status: "failed", ExitCode: -1, Message: "agent restarted while the command was running"})
		}
		a.Log.Infof("resending leftover events of command %s", id)
		a.pump(ctx, ob)
		if ob.Done() {
			a.releaseHold(id)
		}
		ob.Close()
	}
}

const maxBatch = 200

// flushOnce sends the pending events. It returns an error only for retryable failures.
func (a *Agent) flushOnce(ctx context.Context, ob *Outbox) error {
	evs := ob.Pending(maxBatch)
	if len(evs) == 0 {
		return nil
	}
	var resp struct {
		OK      bool `json:"ok"`
		LastSeq *int `json:"last_seq"`
	}
	st, err := a.call(ctx, http.MethodPost, "/commands/"+ob.ID+"/events", map[string]any{"events": evs}, &resp)
	if err != nil {
		return err
	}
	switch {
	case st == http.StatusOK:
		last := evs[len(evs)-1].Seq
		if resp.LastSeq != nil {
			last = *resp.LastSeq
		}
		ob.Ack(last)
		return nil
	case st == http.StatusNotFound || (st >= 400 && st < 500 && st != 401 && st != 408 && st != 429):
		a.Log.Warnf("server refused events of command %s (HTTP %d); dropping them", ob.ID, st)
		ob.Abandon()
		return nil
	default:
		return fmt.Errorf("POST events: HTTP %d", st)
	}
}

// pump sends events until the finished event is acknowledged (or ctx ends).
// It flushes about every FlushInterval and immediately on Kick.
func (a *Agent) pump(ctx context.Context, ob *Outbox) {
	bo := a.newBackoff()
	tick := time.NewTicker(a.FlushInterval)
	defer tick.Stop()
	for !ob.Done() {
		if ctx.Err() != nil {
			// last best-effort flush on shutdown
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = a.flushOnce(c, ob)
			cancel()
			return
		}
		if err := a.flushOnce(ctx, ob); err != nil {
			if ctx.Err() != nil {
				continue
			}
			d := bo.Next()
			a.Log.Warnf("sending events of %s failed: %v (retry in %s)", ob.ID, err, d.Round(time.Millisecond))
			sleepCtx(ctx, d)
			continue
		}
		bo.Reset()
		if ob.Done() {
			return
		}
		if len(ob.Pending(1)) > 0 {
			continue
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		case <-ob.kick:
		}
	}
}
