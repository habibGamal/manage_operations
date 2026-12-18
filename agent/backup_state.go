package main

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// uploadProgress feeds heartbeat.backup.current_upload.
type uploadProgress struct {
	seq   int
	total int64
	sent  atomic.Int64
	start time.Time
}

// backupState holds the ledger plus the runtime state of the backup feature.
//
// Two locks: mu is short and guards the fields below (and the ledger file);
// lock is "the backup mutex", held for a whole cycle, a deploy's backup step,
// a MariaDB reconfiguration or a backup command, so those never overlap.
type backupState struct {
	mu   sync.Mutex
	path string
	led  *Ledger

	lock    sync.Mutex
	waiters atomic.Int32       // commands/deploy steps waiting for lock; the scheduler yields to them
	cancel  context.CancelFunc // of the running cycle, nil when none
	cycling bool

	lastErr   string
	lastLog   string
	upload    *uploadProgress
	binKnown  bool
	binActive bool
	binFile   string
	binDiskMB int64
	binDir    string
	warn      string

	// scheduler (only touched with `lock` held)
	nextRun   time.Time // next attempt (cycle or retry)
	nextFlush time.Time // next FLUSH BINARY LOGS (interval boundary)
	nextHead  time.Time
	nextInfo  time.Time
	bo        *Backoff
	headBo    *Backoff
	wake      chan struct{}
}

func newBackupState() *backupState {
	return &backupState{led: &Ledger{Version: 1, IntervalMinutes: defaultIntervalMinutes}, wake: make(chan struct{}, 1)}
}

// load reads the ledger. A corrupt file is moved aside (never overwritten
// silently) and the agent starts with an empty, disabled ledger; the server's
// head (7.6) then brings it back in line.
func (b *backupState) load(path string) (corrupt string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.path = path
	l, err := loadLedger(path)
	if err != nil {
		if _, serr := os.Stat(path); serr == nil {
			corrupt = path + ".corrupt-" + time.Now().UTC().Format("20060102T150405Z")
			if rerr := os.Rename(path, corrupt); rerr != nil {
				return "", rerr
			}
			b.led = &Ledger{Version: 1, IntervalMinutes: defaultIntervalMinutes}
			return corrupt, nil
		}
		return "", err
	}
	b.led = l
	return "", nil
}

func (b *backupState) snapshot() *Ledger {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.led.clone()
}

// update applies fn to the ledger and persists it atomically.
func (b *backupState) update(fn func(l *Ledger)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	fn(b.led)
	return saveLedger(b.path, b.led)
}

func (b *backupState) poke() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// interrupt cancels the running cycle, if any.
func (b *backupState) interrupt() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		b.cancel()
	}
}

func (b *backupState) setErr(msg string) {
	b.mu.Lock()
	b.lastErr = msg
	b.mu.Unlock()
}

func (b *backupState) setActive(active bool) {
	b.mu.Lock()
	b.binKnown, b.binActive = true, active
	b.mu.Unlock()
}

func (b *backupState) setUnknown() {
	b.mu.Lock()
	b.binKnown = false
	b.mu.Unlock()
}

func (b *backupState) cachedDir() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.binDir
}

func (b *backupState) setDir(d string) {
	b.mu.Lock()
	b.binDir = d
	b.mu.Unlock()
}

// noteBinlogs caches the numbers shown in the heartbeat.
func (b *backupState) noteBinlogs(files []binlogFile) {
	var total int64
	for _, f := range files {
		total += f.Size
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(files) > 0 {
		b.binFile = files[len(files)-1].Name
	}
	b.binDiskMB = total / (1024 * 1024)
}

func (b *backupState) setWarn(w string) {
	b.mu.Lock()
	b.warn = w
	b.mu.Unlock()
}

func (b *backupState) uploading() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.upload != nil
}

// stateLocked is the 7.3 state. Callers hold mu.
func (b *backupState) stateLocked() string {
	l := b.led
	switch {
	case !l.Enabled:
		return "off"
	case l.Halted == haltChainMismatch:
		return "chain_mismatch"
	case b.binKnown && !b.binActive:
		return "needs_restart"
	case b.lastErr != "" || !b.binKnown:
		return "error"
	}
	return "active"
}

func (b *backupState) state() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stateLocked()
}

// heartbeat is the `backup` object of protocol 7.8.
func (b *backupState) heartbeat(now time.Time) map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.led
	waiting, oldest := 0, 0
	var oldestT time.Time
	for _, p := range l.Pieces {
		if p.Confirmed {
			continue
		}
		waiting++
		if t, err := time.Parse(time.RFC3339, p.FileTime); err == nil && (oldestT.IsZero() || t.Before(oldestT)) {
			oldestT = t
		}
	}
	if !oldestT.IsZero() && now.After(oldestT) {
		oldest = int(now.Sub(oldestT) / time.Minute)
	}
	var epoch, confAt, binFile, lastErr, cur any
	if l.Epoch != "" {
		epoch = l.Epoch
	}
	if l.LastConfirmedAt != "" {
		confAt = l.LastConfirmedAt
	}
	if b.binFile != "" {
		binFile = b.binFile
	}
	msg := b.lastErr
	if msg == "" && l.Halted != "" {
		msg = l.HaltedReason
	}
	if b.warn != "" {
		if msg != "" {
			msg += "; "
		}
		msg += b.warn
	}
	if msg != "" {
		lastErr = msg
	}
	if u := b.upload; u != nil {
		pct := 0
		if u.total > 0 {
			pct = int(u.sent.Load() * 100 / u.total)
		}
		kbps := 0
		if el := time.Since(u.start).Seconds(); el > 0 {
			kbps = int(float64(u.sent.Load()) * 8 / 1000 / el)
		}
		cur = map[string]any{"seq": u.seq, "percent": pct, "kbps": kbps}
	}
	return map[string]any{
		"enabled":                l.Enabled,
		"state":                  b.stateLocked(),
		"epoch":                  epoch,
		"interval_minutes":       l.IntervalMinutes,
		"last_confirmed_seq":     l.LastConfirmedSeq,
		"last_confirmed_at":      confAt,
		"waiting_pieces":         waiting,
		"oldest_waiting_minutes": oldest,
		"current_upload":         cur,
		"binlog_file":            binFile,
		"binlog_disk_mb":         b.binDiskMB,
		"last_error":             lastErr,
	}
}

func (a *Agent) backupHeartbeat() map[string]any { return a.bk.heartbeat(time.Now()) }
