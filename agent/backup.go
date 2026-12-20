package main

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var (
	errBackupOff    = errors.New("backup is disabled")
	errBackupHalted = errors.New("backup is stopped (chain_mismatch); a new epoch (backup.enable) is needed")
	errNeedsRestart = errors.New("the binary log is not active (needs_restart)")
	errRestartCycle = errors.New("backup settings changed; starting a new cycle")
	errUploadsHeld  = errors.New("uploads are paused until the server stored the finished event of backup.restore")
)

// permanentError marks failures that retrying quickly cannot fix (the
// scheduler waits longer before the next attempt).
type permanentError struct{ msg string }

func (e *permanentError) Error() string { return e.msg }

func permanent(format string, args ...any) error {
	return &permanentError{msg: fmt.Sprintf(format, args...)}
}

// ---- head (7.6) ----

type headResp struct {
	Enabled         bool        `json:"enabled"`
	Epoch           *string     `json:"epoch"`
	IntervalMinutes int         `json:"interval_minutes"`
	LastSeq         int         `json:"last_seq"`
	LastChain       *string     `json:"last_chain"`
	LastGtidTo      *string     `json:"last_gtid_to"`
	FullEveryDays   *int        `json:"full_every_days"` // 8.1
	FullHour        *int        `json:"full_hour"`
	LastVerify      *lastVerify `json:"last_verify"` // 9.3
}

// followFull copies the server's full copy settings into the ledger update.
func followFull(l *Ledger, h *headResp) {
	if h.FullEveryDays != nil && *h.FullEveryDays > 0 {
		l.FullEveryDays = clampFullEvery(*h.FullEveryDays)
	}
	if h.FullHour != nil && *h.FullHour >= 0 {
		l.FullHour = clampFullHour(*h.FullHour)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

type reconcileOutcome int

const (
	reconcileNone   reconcileOutcome = iota
	reconcileRewind                  // pieces were set back to waiting; keep uploading
	reconcileAbort                   // epoch, enabled or halt changed; end the cycle
)

func (a *Agent) fetchHead(ctx context.Context) (*headResp, error) {
	var h headResp
	st, err := a.call(ctx, http.MethodGet, "/backup/head", nil, &h)
	if err != nil {
		return nil, err
	}
	if st != http.StatusOK {
		return nil, fmt.Errorf("GET /backup/head: HTTP %d", st)
	}
	a.noteLastVerify(h.LastVerify, true)
	return &h, nil
}

// syncHead fetches the head and reconciles the ledger with it. The caller
// holds the backup lock.
func (a *Agent) syncHead(ctx context.Context) (reconcileOutcome, error) {
	h, err := a.fetchHead(ctx)
	if err != nil {
		return reconcileNone, err
	}
	return a.reconcile(h)
}

// reconcile compares the server's head with the ledger (7.6). The server's
// wish for enabled / interval / epoch wins; then the sequence numbers and the
// chain are compared.
func (a *Agent) reconcile(h *headResp) (reconcileOutcome, error) {
	b := a.bk
	l := b.snapshot()
	srvEpoch := deref(h.Epoch)
	if l.HoldEpoch != "" {
		return reconcileNone, nil // the restore's new epoch is not on the server yet (8.8)
	}

	if !h.Enabled {
		if l.Enabled {
			a.Log.Infof("backup: server wants backup disabled; following")
			if err := b.update(func(l *Ledger) { l.Enabled = false }); err != nil {
				return reconcileNone, err
			}
			b.setErr("")
			return reconcileAbort, nil
		}
		return reconcileNone, nil
	}
	if srvEpoch != "" && (!l.Enabled || l.Epoch != srvEpoch) {
		a.Log.Infof("backup: following the server: enabled, epoch %s, every %d min", srvEpoch, clampInterval(h.IntervalMinutes))
		iv := h.IntervalMinutes
		if iv <= 0 {
			iv = l.IntervalMinutes
		}
		if err := b.update(func(l *Ledger) { l.startEpoch(srvEpoch, iv); followFull(l, h) }); err != nil {
			return reconcileNone, err
		}
		b.setErr("")
		b.rescheduleNow()
		return reconcileAbort, nil
	}
	if srvEpoch == "" || !l.Enabled {
		return reconcileNone, nil
	}
	if iv := clampInterval(h.IntervalMinutes); h.IntervalMinutes > 0 && iv != l.IntervalMinutes {
		a.Log.Infof("backup: server interval %d min replaces %d min", iv, l.IntervalMinutes)
		if err := b.update(func(l *Ledger) { l.IntervalMinutes = iv }); err != nil {
			return reconcileNone, err
		}
	}
	if (h.FullEveryDays != nil && clampFullEvery(*h.FullEveryDays) != l.FullEveryDays && *h.FullEveryDays > 0) ||
		(h.FullHour != nil && *h.FullHour >= 0 && clampFullHour(*h.FullHour) != l.FullHour) {
		a.Log.Infof("backup: following the server's full copy settings")
		if err := b.update(func(l *Ledger) { followFull(l, h) }); err != nil {
			return reconcileNone, err
		}
	}
	if l.Halted != "" {
		return reconcileNone, nil
	}

	// Same epoch: compare progress.
	s, lc := h.LastSeq, l.LastConfirmedSeq
	srvChain := deref(h.LastChain)
	switch {
	case s > lc:
		if s > l.lastSeq() {
			return reconcileNone, permanent("the server holds %d pieces but the agent only knows %d: pieces missing, a new epoch is needed", s, l.lastSeq())
		}
		return reconcileNone, nil // stored but not confirmed here: the resend answers already_stored
	case s == lc:
		if s > 0 && srvChain != "" && srvChain != l.Chain {
			return reconcileAbort, a.haltChain(fmt.Sprintf("the server's chain after piece %d differs from the agent's", s))
		}
		return reconcileNone, nil
	}
	// The server is behind (restored from a backup, lost pieces).
	var chain, gtid string
	if s > 0 {
		p := l.piece(s)
		if p == nil {
			return reconcileNone, permanent("the server is at piece %d but the agent no longer has it: pieces missing, a new epoch is needed", s)
		}
		if srvChain != "" && p.Chain != "" && srvChain != p.Chain {
			return reconcileAbort, a.haltChain(fmt.Sprintf("the server's chain after piece %d differs from the agent's", s))
		}
		chain, gtid = p.Chain, p.GtidTo
	}
	a.Log.Warnf("backup: server is behind (last_seq %d, agent confirmed %d); resending from piece %d", s, lc, s+1)
	err := b.update(func(l *Ledger) {
		for i := range l.Pieces {
			if l.Pieces[i].Seq > s {
				l.Pieces[i].Confirmed = false
				l.Pieces[i].ConfirmedAt = ""
			}
		}
		l.LastConfirmedSeq, l.Chain, l.LastGtidTo = s, chain, gtid
		if s == 0 {
			l.LastConfirmedAt = ""
		}
	})
	return reconcileRewind, err
}

// haltChain stops uploads until a new epoch starts (7.3 chain_mismatch).
func (a *Agent) haltChain(reason string) error {
	a.Log.Errorf("backup: chain mismatch: %s; uploads stopped until backup.enable starts a new epoch", reason)
	return a.bk.update(func(l *Ledger) { l.Halted, l.HaltedReason = haltChainMismatch, "chain mismatch: "+reason })
}

// rescheduleNow makes the next scheduler tick run a cycle with a FLUSH.
func (b *backupState) rescheduleNow() {
	b.nextRun, b.nextFlush = time.Time{}, time.Time{}
}

// intervalDur is the configured interval (tests may override it).
func (a *Agent) intervalDur(l *Ledger) time.Duration {
	if a.IntervalOverride > 0 {
		return a.IntervalOverride
	}
	return time.Duration(l.IntervalMinutes) * time.Minute
}

// scheduleAfterFlush: a FLUSH just happened, the next one is one interval away.
func (a *Agent) scheduleAfterFlush() {
	next := time.Now().Add(a.intervalDur(a.bk.snapshot()))
	a.bk.nextRun, a.bk.nextFlush = next, next
}

// ---- epoch / binlog preparation ----

// ensureEpochFirstFile starts the epoch on the binary log: FLUSH, and the new
// (open) file becomes epoch_first_file (7.4 step 3, 7.9).
func (a *Agent) ensureEpochFirstFile(ctx context.Context) (flushed bool, err error) {
	l := a.bk.snapshot()
	if !l.Enabled || l.EpochFirstFile != "" {
		return false, nil
	}
	if err := a.flushBinaryLogs(ctx); err != nil {
		return false, err
	}
	files, err := a.showBinaryLogs(ctx)
	if err != nil {
		return true, err
	}
	first := files[len(files)-1].Name
	a.Log.Infof("backup: epoch %s starts with %s", l.Epoch, first)
	return true, a.bk.update(func(l *Ledger) {
		if l.EpochFirstFile == "" {
			l.EpochFirstFile = first
		}
	})
}

// planPieces turns closed binlog files that are not in the ledger yet into
// waiting pieces (7.4 steps 2-4).
func (a *Agent) planPieces(ctx context.Context, files []binlogFile) error {
	l := a.bk.snapshot()
	firstNum, ok := binlogNum(l.EpochFirstFile)
	if !ok {
		return fmt.Errorf("unexpected epoch_first_file %q", l.EpochFirstFile)
	}
	closed := files[:len(files)-1]
	expect := firstNum
	if n := len(l.Pieces); n > 0 {
		last, ok := binlogNum(l.Pieces[n-1].File)
		if !ok {
			return fmt.Errorf("unexpected binlog name %q in the ledger", l.Pieces[n-1].File)
		}
		expect = last + 1
	}
	var cand []binlogFile
	for _, f := range closed {
		n, ok := binlogNum(f.Name)
		if !ok {
			return fmt.Errorf("unexpected binlog name %q", f.Name)
		}
		if n >= expect {
			cand = append(cand, f)
		}
	}
	if len(cand) == 0 {
		return nil
	}
	for i, f := range cand {
		if n, _ := binlogNum(f.Name); n != expect+i {
			return permanent("binlog file %s%s is missing: pieces missing, a new epoch is needed", binlogPrefix(f.Name), fmt.Sprintf("%06d", expect+i))
		}
	}
	gtids := map[string]string{}
	gtid := func(file string) (string, error) {
		if g, ok := gtids[file]; ok {
			return g, nil
		}
		g, err := a.gtidListOf(ctx, file)
		if err == nil {
			gtids[file] = g
		}
		return g, err
	}
	byName := map[string]int{}
	for i, f := range files {
		byName[f.Name] = i
	}
	var add []Piece
	seq := l.lastSeq()
	for _, f := range cand {
		from, err := gtid(f.Name)
		if err != nil {
			return err
		}
		to, err := gtid(files[byName[f.Name]+1].Name)
		if err != nil {
			return err
		}
		seq++
		p := Piece{Seq: seq, File: f.Name, GtidFrom: from, GtidTo: to, RawSize: f.Size}
		if !f.MTime.IsZero() {
			p.FileTime = f.MTime.UTC().Format(time.RFC3339)
		}
		add = append(add, p)
	}
	return a.bk.update(func(l *Ledger) { l.Pieces = append(l.Pieces, add...) })
}

func binlogPrefix(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[:i+1]
	}
	return name
}

// ---- piece files and upload (7.4 step 5, 7.5) ----

type preparedPiece struct {
	path string
	sha  string
	raw  int64
	size int64
}

// preparePiece gzips the binlog file into a temp file; sha is the SHA-256 of
// the compressed bytes. gzip output is deterministic (no name, no mtime), so
// a retry produces the same bytes and the same sha.
func (a *Agent) preparePiece(dir string, p Piece) (*preparedPiece, error) {
	src, err := os.Open(filepath.Join(dir, p.File))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, permanent("binlog file %s is gone: pieces missing, a new epoch is needed", p.File)
		}
		return nil, err
	}
	defer src.Close()
	if err := os.MkdirAll(a.P.BackupTmpDir(), 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(a.P.BackupTmpDir(), "piece-*.gz")
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	gw := gzip.NewWriter(io.MultiWriter(tmp, h))
	raw, err := io.Copy(gw, src)
	if err == nil {
		err = gw.Close()
	}
	st, serr := tmp.Stat()
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = serr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return nil, err
	}
	return &preparedPiece{path: tmp.Name(), sha: hex.EncodeToString(h.Sum(nil)), raw: raw, size: st.Size()}, nil
}

type progressReader struct {
	r  io.Reader
	up *uploadProgress
}

func (p progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.up.sent.Add(int64(n))
	return n, err
}

// putOnce sends the piece; the body is read from the temp file.
func (a *Agent) putOnce(ctx context.Context, l *Ledger, p Piece, pp *preparedPiece, up *uploadProgress) (int, []byte, error) {
	f, err := os.Open(pp.path)
	if err != nil {
		return 0, nil, err
	}
	defer f.Close()
	a.mu.Lock()
	base, key := a.baseURL(), ""
	if a.cfg != nil {
		key = a.cfg.AgentKey
	}
	a.mu.Unlock()
	up.sent.Store(0)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"/backup/pieces/"+strconv.Itoa(p.Seq), progressReader{f, up})
	if err != nil {
		return 0, nil, err
	}
	req.ContentLength = pp.size
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Agent-Version", a.Version)
	req.Header.Set("X-Backup-Epoch", l.Epoch)
	req.Header.Set("X-Piece-Sha256", pp.sha)
	req.Header.Set("X-Binlog-File", p.File)
	req.Header.Set("X-Gtid-From", p.GtidFrom)
	req.Header.Set("X-Gtid-To", p.GtidTo)
	req.Header.Set("X-Raw-Size", strconv.FormatInt(pp.raw, 10))
	req.Header.Set("X-Prev-Chain", l.Chain)
	resp, err := a.uploadClient().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, body, nil
}

func (a *Agent) uploadClient() *http.Client {
	if a.UploadHTTP != nil {
		return a.UploadHTTP
	}
	return &http.Client{} // no overall timeout: ctx bounds each upload
}

func (a *Agent) put(ctx context.Context, l *Ledger, p Piece, pp *preparedPiece, up *uploadProgress) (int, []byte, error) {
	c, cancel := context.WithTimeout(ctx, a.UploadTimeout)
	defer cancel()
	key := a.agentKey()
	st, body, err := a.putOnce(c, l, p, pp, up)
	if err == nil && st == http.StatusUnauthorized {
		if rerr := a.reenroll(c, key); rerr != nil {
			return st, body, rerr
		}
		return a.putOnce(c, l, p, pp, up)
	}
	return st, body, err
}

type receipt struct {
	Seq        int    `json:"seq"`
	Sha256     string `json:"sha256"`
	Chain      string `json:"chain"`
	Status     string `json:"status"`
	ReceivedAt string `json:"received_at"`
}

// sendPiece uploads the first waiting piece and handles the answer (7.5).
// nil = confirmed. errRetry (internal) = the ledger changed, run the loop again.
var errRetry = errors.New("retry")

func (a *Agent) sendPiece(ctx context.Context, p Piece, reconciles *int) error {
	b := a.bk
	l := b.snapshot()
	if p.Seq != l.LastConfirmedSeq+1 {
		return permanent("ledger is inconsistent: piece %d is next but %d is confirmed", p.Seq, l.LastConfirmedSeq)
	}
	dir, err := a.binlogDir(ctx)
	if err != nil {
		return err
	}
	pp, err := a.preparePiece(dir, p)
	if err != nil {
		return err
	}
	defer os.Remove(pp.path)

	up := &uploadProgress{seq: p.Seq, total: pp.size, start: time.Now()}
	b.mu.Lock()
	b.upload = up
	b.mu.Unlock()
	a.kickHeartbeat()
	st, body, err := a.put(ctx, l, p, pp, up)
	b.mu.Lock()
	b.upload = nil
	b.mu.Unlock()
	a.kickHeartbeat()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("upload of piece %d failed: %w", p.Seq, urlErrShort(err))
	}

	var e struct {
		Error       string `json:"error"`
		Epoch       string `json:"epoch"`
		ExpectedSeq int    `json:"expected_seq"`
	}
	_ = json.Unmarshal(body, &e)
	switch {
	case st == http.StatusOK || st == http.StatusCreated:
		return a.confirm(l, p, pp, body)
	case st == http.StatusUnprocessableEntity:
		return fmt.Errorf("piece %d: server answered %s (damaged in transit?), will retry", p.Seq, orStr(e.Error, "HTTP 422"))
	case st == http.StatusConflict:
		if e.Error == "seq_conflict" {
			return permanent("piece %d: seq_conflict, the server holds a different piece under that number; a new epoch is needed", p.Seq)
		}
		*reconciles++
		a.Log.Warnf("backup: server answered 409 %s for piece %d; asking for the head", orStr(e.Error, "?"), p.Seq)
		out, herr := a.syncHead(ctx)
		if herr != nil {
			return fmt.Errorf("after 409 %s: %w", e.Error, herr)
		}
		switch out {
		case reconcileAbort:
			return errRestartCycle
		case reconcileRewind:
			if *reconciles > 3 {
				return permanent("the server keeps answering 409 %s", e.Error)
			}
			return errRetry
		}
		switch e.Error {
		case "chain_mismatch":
			return a.haltChain(fmt.Sprintf("the server rejected prev chain for piece %d", p.Seq))
		case "gtid_gap":
			return permanent("piece %d: gtid_gap, the server's last GTID position differs from the start of %s; a new epoch is needed", p.Seq, p.File)
		case "unexpected_seq":
			return permanent("piece %d: the server expects seq %d but its head agrees with the agent; a new epoch is needed", p.Seq, e.ExpectedSeq)
		case "wrong_epoch":
			return permanent("piece %d: wrong_epoch (server epoch %s, agent epoch %s)", p.Seq, e.Epoch, l.Epoch)
		}
		return permanent("piece %d: server answered 409 %s", p.Seq, e.Error)
	default:
		return fmt.Errorf("upload of piece %d: HTTP %d", p.Seq, st)
	}
}

func orStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// urlErrShort unwraps *url.Error so logs do not repeat the whole URL.
func urlErrShort(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// confirm checks the receipt against the agent's own chain computation.
func (a *Agent) confirm(l *Ledger, p Piece, pp *preparedPiece, body []byte) error {
	var r receipt
	if err := json.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("piece %d: unreadable receipt: %w", p.Seq, err)
	}
	want := chainNext(l.Chain, pp.sha)
	if r.Seq != p.Seq || r.Sha256 != pp.sha || r.Chain != want {
		return a.haltChain(fmt.Sprintf("receipt for piece %d (sha %.12s, chain %.12s) does not match the agent's (sha %.12s, chain %.12s)", p.Seq, r.Sha256, r.Chain, pp.sha, want))
	}
	at := r.ReceivedAt
	if _, err := time.Parse(time.RFC3339, at); err != nil {
		at = time.Now().UTC().Format(time.RFC3339)
	}
	err := a.bk.update(func(l *Ledger) {
		q := l.piece(p.Seq)
		if q == nil || q.Confirmed {
			return
		}
		q.Confirmed, q.Sha256, q.Chain, q.ConfirmedAt, q.RawSize = true, pp.sha, want, at, pp.raw
		l.Chain, l.LastConfirmedSeq, l.LastConfirmedAt, l.LastGtidTo = want, p.Seq, at, q.GtidTo
		l.trim()
	})
	if err != nil {
		a.Log.Errorf("backup: cannot save the ledger: %v", err)
	}
	a.Log.Infof("backup: piece %d (%s, %d bytes raw, %s) confirmed", p.Seq, p.File, pp.raw, orStr(r.Status, "stored"))
	return nil
}

// uploadWaiting sends every waiting piece, in order.
func (a *Agent) uploadWaiting(ctx context.Context) error {
	reconciles := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		l := a.bk.snapshot()
		if !l.Enabled {
			return errBackupOff
		}
		if l.Halted != "" {
			return errBackupHalted
		}
		w := l.waiting()
		if len(w) == 0 {
			return nil
		}
		err := a.sendPiece(ctx, w[0], &reconciles)
		if err == errRetry {
			continue
		}
		if err != nil {
			if l2 := a.bk.snapshot(); l2.Halted != "" {
				return errBackupHalted
			}
			return err
		}
	}
}

// ---- one cycle (7.4) ----

// backupCycle makes and uploads pieces. The caller holds the backup lock.
// flush=false is used for retries so a flaky network does not create files.
// flushed reports whether FLUSH BINARY LOGS succeeded in this call. A head
// that cannot be fetched does not stop the pieces from being made (they wait
// in the ledger); it only stops the upload (7.6: compare before sending).
func (a *Agent) backupCycle(ctx context.Context, flush bool) (flushed bool, err error) {
	b := a.bk
	enabled := func() error {
		l := b.snapshot()
		switch {
		case !l.Enabled:
			return errBackupOff
		case l.Halted != "":
			return errBackupHalted
		case l.HoldEpoch != "":
			return errUploadsHeld
		}
		return nil
	}
	if err := enabled(); err != nil {
		return false, err
	}
	var headErr error
	if out, err := a.syncHead(ctx); err != nil {
		headErr = fmt.Errorf("cannot reach manage_operations: %w", err)
	} else if out == reconcileAbort {
		return false, errRestartCycle
	}
	if err := enabled(); err != nil {
		return false, err
	}
	s, err := a.binlogSettings(ctx)
	if err != nil {
		b.setUnknown()
		return false, err
	}
	b.setActive(s.ok())
	if !s.ok() {
		return false, errNeedsRestart
	}
	did, err := a.ensureEpochFirstFile(ctx)
	if err != nil {
		return did, err
	}
	if did {
		flushed, flush = true, false // the epoch's own FLUSH is this interval's flush
	}
	if flush {
		if err := a.flushBinaryLogs(ctx); err != nil {
			return flushed, err
		}
		flushed = true
	}
	files, err := a.showBinaryLogs(ctx)
	if err != nil {
		return flushed, err
	}
	if err := a.planPieces(ctx, files); err != nil {
		return flushed, err
	}
	uerr := headErr
	if headErr == nil {
		uerr = a.uploadWaiting(ctx)
	}
	a.cleanup(ctx, files)
	return flushed, uerr
}

// cleanup applies 7.7: purge confirmed files older than 7 days and warn about
// files that stayed unconfirmed for more than 10.
func (a *Agent) cleanup(ctx context.Context, files []binlogFile) {
	l := a.bk.snapshot()
	now := time.Now()
	if n := unconfirmedOld(files, l, now); n > 0 {
		a.bk.setWarn(fmt.Sprintf("%d binlog file(s) have been unconfirmed for more than 10 days", n))
	} else {
		a.bk.setWarn("")
	}
	target := selectPurge(files, l.confirmedFiles(), now)
	if target == "" || ctx.Err() != nil {
		return
	}
	if _, err := a.sql(ctx, "PURGE BINARY LOGS TO '"+target+"'"); err != nil {
		a.Log.Warnf("backup: purge failed: %v", err)
		return
	}
	a.Log.Infof("backup: purged binary logs before %s", target)
	_, _ = a.showBinaryLogs(ctx) // refresh the cached disk usage
}

// refreshBinlogInfo updates the cached binlog state between cycles.
func (a *Agent) refreshBinlogInfo(ctx context.Context) {
	s, err := a.binlogSettings(ctx)
	if err != nil {
		a.bk.setUnknown()
		a.bk.setErr("MariaDB: " + err.Error())
		return
	}
	a.bk.setActive(s.ok())
	a.bk.mu.Lock()
	if strings.HasPrefix(a.bk.lastErr, "MariaDB") {
		a.bk.lastErr = "" // it answers again
	}
	a.bk.mu.Unlock()
	if s.ok() {
		_, _ = a.showBinaryLogs(ctx)
	}
}

// cycleLocked runs backupCycle with a cancel handle so commands can interrupt
// it, then records the outcome for the scheduler and the heartbeat.
func (a *Agent) cycleLocked(ctx context.Context, flush bool, timeout time.Duration) (bool, error) {
	b := a.bk
	var c context.Context
	var cancel context.CancelFunc
	if timeout > 0 {
		c, cancel = context.WithTimeout(ctx, timeout)
	} else {
		c, cancel = context.WithCancel(ctx)
	}
	b.mu.Lock()
	b.cancel, b.cycling = cancel, true
	b.mu.Unlock()
	flushed, err := a.backupCycle(c, flush)
	interrupted := c.Err() != nil && ctx.Err() == nil && errors.Is(err, context.Canceled)
	timedOut := errors.Is(c.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	b.mu.Lock()
	b.cancel, b.cycling = nil, false
	b.mu.Unlock()
	cancel()
	if interrupted {
		err = errRestartCycle
	} else if timedOut && err != nil {
		err = fmt.Errorf("timed out after %s: %w", timeout, err)
	}
	a.afterCycle(flushed, err)
	return flushed, err
}

// afterCycle updates schedule, error text and log after a cycle.
func (a *Agent) afterCycle(flushed bool, err error) {
	b := a.bk
	now := time.Now()
	l := b.snapshot()
	if flushed {
		b.nextFlush = now.Add(a.intervalDur(l))
	}
	var perm *permanentError
	switch {
	case err == nil:
		b.nextRun = b.nextFlush
		b.bo.Reset()
		b.setErr("")
		_ = b.update(func(l *Ledger) { l.LastCycleAt = now.UTC().Format(time.RFC3339) })
		b.lastLog = ""
	case errors.Is(err, errNeedsRestart):
		b.nextRun = now.Add(a.BackupRecheck)
		b.setErr("")
	case errors.Is(err, errRestartCycle):
		b.nextRun = time.Time{}
	case errors.Is(err, errBackupOff), errors.Is(err, errBackupHalted), errors.Is(err, errUploadsHeld):
		b.nextRun = now.Add(a.BackupRecheck)
	case errors.Is(err, context.Canceled):
		// agent shutting down
	default:
		d := b.bo.Next()
		if errors.As(err, &perm) && d < a.BackupRecheck {
			d = a.BackupRecheck
		}
		b.nextRun = now.Add(d)
		b.setErr(err.Error())
		if err.Error() != b.lastLog {
			a.Log.Warnf("backup: %v (retry in %s)", err, d.Round(time.Millisecond))
			b.lastLog = err.Error()
		}
	}
}

// ---- locking ----

// lockBackup takes the backup mutex, waiting at most timeout. With interrupt
// it also asks a running cycle to stop so the wait is short.
func (a *Agent) lockBackup(ctx context.Context, timeout time.Duration, interrupt bool) error {
	deadline := time.Now().Add(timeout)
	a.bk.waiters.Add(1)
	defer a.bk.waiters.Add(-1)
	for {
		if a.bk.lock.TryLock() {
			return nil
		}
		if interrupt {
			a.bk.interrupt()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("a backup cycle is still running after %s", timeout)
		}
		sleepCtx(ctx, 20*time.Millisecond)
	}
}

// ---- scheduler ----

// backupInit loads the ledger and, when backup is enabled, probes MariaDB so
// the first heartbeat reports a real state.
func (a *Agent) backupInit(ctx context.Context) {
	b := a.bk
	b.bo = a.newBackoff()
	b.headBo = a.newBackoff()
	b.fullBo = a.newBackoff()
	_ = os.RemoveAll(a.P.BackupTmpDir())
	corrupt, err := b.load(a.P.LedgerFile())
	if err != nil {
		a.Log.Errorf("backup: cannot read %s: %v (backup stays off)", a.P.LedgerFile(), err)
	} else if corrupt != "" {
		a.Log.Errorf("backup: ledger was unreadable and moved to %s; starting empty", corrupt)
	}
	a.dropStaleFulls()
	a.cleanFullTmp()
	l := b.snapshot()
	if l.Enabled {
		pc, cancel := context.WithTimeout(ctx, 15*time.Second)
		a.refreshBinlogInfo(pc)
		cancel()
		if t, err := time.Parse(time.RFC3339, l.LastCycleAt); err == nil {
			b.nextRun = t.Add(a.intervalDur(l))
			b.nextFlush = b.nextRun
		}
	}
	b.mu.Lock()
	b.lastErr = ""
	if !b.binKnown && l.Enabled {
		b.lastErr = "MariaDB is not answering"
	}
	b.mu.Unlock()
}

func (a *Agent) backupLoop(ctx context.Context) {
	t := time.NewTicker(a.BackupTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-a.bk.wake:
		}
		a.backupTick(ctx)
	}
}

func (a *Agent) backupTick(ctx context.Context) {
	b := a.bk
	if b.waiters.Load() > 0 || !b.lock.TryLock() {
		return
	}
	defer b.lock.Unlock()
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	l := b.snapshot()
	on := func(l *Ledger) bool { return l.Enabled && l.Halted == "" && l.HoldEpoch == "" }
	if !on(l) {
		if now.After(b.nextHead) && l.HoldEpoch == "" {
			if _, err := a.syncHead(ctx); err != nil {
				b.nextHead = now.Add(b.headBo.Next())
				if m := "head: " + err.Error(); m != b.lastLog {
					a.Log.Warnf("backup: cannot read the server's head: %v", err)
					b.lastLog = m
				}
			} else {
				b.headBo.Reset()
				b.lastLog = ""
				b.nextHead = now.Add(a.BackupRecheck)
			}
			l = b.snapshot()
		}
		if !on(l) {
			return
		}
	}
	if now.Before(b.nextRun) {
		if now.After(b.nextInfo) {
			a.refreshBinlogInfo(ctx)
			b.nextInfo = now.Add(a.BackupInfoEvery)
		}
		a.maybeStartFull(ctx, now)
		return
	}
	b.nextInfo = now.Add(a.BackupInfoEvery)
	a.cycleLocked(ctx, !now.Before(b.nextFlush), 0)
	a.maybeStartFull(ctx, time.Now())
}

// ---- backup commands (7.1) ----

func parseBackupArgs(raw json.RawMessage) (map[string]json.RawMessage, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" || s == "[]" {
		return map[string]json.RawMessage{}, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, errors.New("args must be a JSON object")
	}
	return m, nil
}

// intervalArg reads interval_minutes: a number or numeric string; missing or
// null = 30; the result is clamped to 5..240.
func intervalArg(m map[string]json.RawMessage) (int, error) {
	raw, ok := m["interval_minutes"]
	if !ok || strings.TrimSpace(string(raw)) == "null" {
		return defaultIntervalMinutes, nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0, errors.New("interval_minutes must be a number")
		}
		v, perr := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if perr != nil {
			return 0, errors.New("interval_minutes must be a number")
		}
		f = v
	}
	switch {
	case f != f: // NaN
		return 0, errors.New("interval_minutes must be a number")
	case f >= maxIntervalMinutes:
		return maxIntervalMinutes, nil
	case f < minIntervalMinutes:
		return minIntervalMinutes, nil
	}
	return int(f), nil
}

func isBackupCommand(t string) bool { return strings.HasPrefix(t, "backup.") }

func (a *Agent) runBackupCommand(ctx context.Context, cmd *Command, em *Emitter) Finish {
	fail := func(format string, args ...any) Finish {
		return Finish{Status: "failed", ExitCode: 1, Message: fmt.Sprintf(format, args...)}
	}
	args, err := parseBackupArgs(cmd.Args)
	if err != nil {
		return fail("%v", err)
	}
	switch cmd.Type {
	case "backup.enable":
		iv, err := intervalArg(args)
		if err != nil {
			return fail("%v", err)
		}
		days, err := numberArg(args, "full_every_days", defaultFullEveryDays, 1, maxFullEveryDays)
		if err != nil {
			return fail("%v", err)
		}
		hour, err := numberArg(args, "full_hour", defaultFullHour, 0, 23)
		if err != nil {
			return fail("%v", err)
		}
		return a.cmdEnable(ctx, cmd.ID, iv, days, hour, em)
	case "backup.disable":
		return a.cmdDisable(ctx, em)
	case "backup.now":
		return a.cmdNow(ctx, em)
	case "backup.apply_config":
		return a.cmdApplyConfig(ctx, em)
	case "backup.verify":
		return a.cmdVerify(ctx, em)
	case "backup.full_now":
		return a.cmdFullNow(ctx, args, em)
	case "backup.restore":
		return a.cmdRestore(ctx, cmd, args, em)
	}
	return fail("unknown backup command %q", cmd.Type)
}

// numberArg reads an optional integer arg (number or numeric string), clamped
// to lo..hi; missing or null = def.
func numberArg(m map[string]json.RawMessage, key string, def, lo, hi int) (int, error) {
	raw, ok := m[key]
	if !ok || strings.TrimSpace(string(raw)) == "null" {
		return def, nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0, fmt.Errorf("%s must be a number", key)
		}
		v, perr := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if perr != nil {
			return 0, fmt.Errorf("%s must be a number", key)
		}
		f = v
	}
	switch {
	case f != f:
		return 0, fmt.Errorf("%s must be a number", key)
	case f >= float64(hi):
		return hi, nil
	case f < float64(lo):
		return lo, nil
	}
	return int(f), nil
}

func (a *Agent) cmdEnable(ctx context.Context, id string, interval, fullDays, fullHour int, em *Emitter) Finish {
	b := a.bk
	a.cancelFull(0) // a new epoch makes unfinished copies useless
	if err := a.lockBackup(ctx, a.BackupStepTimeout, true); err != nil {
		return Finish{Status: "failed", ExitCode: 1, Message: err.Error()}
	}
	defer b.lock.Unlock()
	l := b.snapshot()
	var err error
	if l.Enabled && l.Epoch == id {
		err = b.update(func(l *Ledger) { // same command again (7.6 may have adopted it)
			l.IntervalMinutes = interval
			l.FullEveryDays, l.FullHour = fullDays, fullHour
		})
	} else {
		err = b.update(func(l *Ledger) {
			l.startEpoch(id, interval)
			l.FullEveryDays, l.FullHour = fullDays, fullHour
		})
	}
	if err != nil {
		return Finish{Status: "failed", ExitCode: 1, Message: "cannot save the backup ledger: " + err.Error()}
	}
	b.setErr("")
	b.rescheduleNow()
	defer b.poke()
	em.Log("agent", fmt.Sprintf("backup enabled: epoch %s, every %d min, full copy every %d day(s) from %02d:00", id, interval, fullDays, fullHour))
	s, err := a.binlogSettings(ctx)
	if err != nil {
		b.setUnknown()
		return Finish{Status: "failed", ExitCode: 1, Message: "backup enabled (epoch " + id + ") but MariaDB does not answer: " + err.Error()}
	}
	b.setActive(s.ok())
	if !s.ok() {
		return Finish{Status: "succeeded", Message: fmt.Sprintf("backup enabled (epoch %s, every %d min); the binary log is not active yet (%s): state needs_restart, run backup.apply_config or deploy", id, interval, s)}
	}
	if _, err := a.ensureEpochFirstFile(ctx); err != nil {
		return Finish{Status: "failed", ExitCode: 1, Message: "backup enabled but the epoch could not start: " + err.Error()}
	}
	a.scheduleAfterFlush()
	l = b.snapshot()
	return Finish{Status: "succeeded", Message: fmt.Sprintf("backup enabled (epoch %s, every %d min), first file %s", id, interval, l.EpochFirstFile)}
}

func (a *Agent) cmdDisable(ctx context.Context, em *Emitter) Finish {
	b := a.bk
	a.cancelFull(0)
	if err := a.lockBackup(ctx, a.BackupStepTimeout, true); err != nil {
		return Finish{Status: "failed", ExitCode: 1, Message: err.Error()}
	}
	defer b.lock.Unlock()
	l := b.snapshot()
	if err := b.update(func(l *Ledger) { l.Enabled = false }); err != nil {
		return Finish{Status: "failed", ExitCode: 1, Message: "cannot save the backup ledger: " + err.Error()}
	}
	b.setErr("")
	msg := "backup disabled"
	if !l.Enabled {
		msg = "backup was already disabled"
	}
	if w := len(l.waiting()); w > 0 {
		msg += fmt.Sprintf(" (%d piece(s) were still waiting and are not uploaded)", w)
	}
	return Finish{Status: "succeeded", Message: msg}
}

func (a *Agent) cmdNow(ctx context.Context, em *Emitter) Finish {
	b := a.bk
	if err := a.lockBackup(ctx, a.BackupStepTimeout, false); err != nil {
		return Finish{Status: "failed", ExitCode: 1, Message: err.Error()}
	}
	defer b.lock.Unlock()
	before := b.snapshot().LastConfirmedSeq
	_, err := a.cycleLocked(ctx, true, a.BackupNowTimeout)
	l := b.snapshot()
	n := l.LastConfirmedSeq - before
	switch {
	case err == nil:
		return Finish{Status: "succeeded", Message: fmt.Sprintf("%d piece(s) uploaded, last confirmed seq %d", n, l.LastConfirmedSeq)}
	case errors.Is(err, errBackupOff):
		return Finish{Status: "failed", ExitCode: 1, Message: "backup is disabled"}
	case errors.Is(err, errBackupHalted):
		return Finish{Status: "failed", ExitCode: 1, Message: errBackupHalted.Error()}
	case errors.Is(err, errUploadsHeld):
		return Finish{Status: "failed", ExitCode: 1, Message: errUploadsHeld.Error()}
	case errors.Is(err, errNeedsRestart):
		return Finish{Status: "failed", ExitCode: 1, Message: "backup is not active: " + errNeedsRestart.Error()}
	}
	return Finish{Status: "failed", ExitCode: 1, Message: fmt.Sprintf("%d piece(s) uploaded, %d still waiting: %v", n, len(l.waiting()), err)}
}

func (a *Agent) cmdApplyConfig(ctx context.Context, em *Emitter) Finish {
	b := a.bk
	if err := a.lockBackup(ctx, a.BackupStepTimeout, true); err != nil {
		return Finish{Status: "failed", ExitCode: 1, Message: err.Error()}
	}
	defer b.lock.Unlock()
	defer b.poke()
	err := a.applyDBConfig(ctx, em.Step, func(line string) { em.Log("agent", line) })
	if err != nil {
		b.setUnknown()
		return Finish{Status: "failed", ExitCode: 1, Message: err.Error()}
	}
	b.setErr("")
	a.scheduleAfterFlush()
	l := b.snapshot()
	msg := "MariaDB restarted, binary log active"
	if l.Enabled && l.EpochFirstFile != "" {
		msg += ", epoch " + l.Epoch + " starts with " + l.EpochFirstFile
	}
	return Finish{Status: "succeeded", Message: msg}
}

// ---- deploy integration (7.9) ----

// backupStep is deploy step 1. It returns a note for finished.message when the
// step failed; a failed backup never fails the deploy.
func (d *deployRun) backupStep(ctx context.Context) string {
	a := d.a
	const key, label = "backup", "Backup"
	l := a.bk.snapshot()
	if !l.Enabled || l.Halted != "" || l.HoldEpoch != "" {
		d.em.Step(key, label, "skipped")
		return ""
	}
	pc, cancel := context.WithTimeout(ctx, 15*time.Second)
	s, err := a.binlogSettings(pc)
	cancel()
	if err == nil && !s.ok() {
		a.bk.setActive(false)
		d.note("backup: the binary log is not active, nothing to back up")
		d.em.Step(key, label, "skipped")
		return ""
	}
	d.em.Step(key, label, "started")
	failed := func(reason string) string {
		d.note("backup failed: %s", reason)
		d.em.Step(key, label, "failed")
		return reason
	}
	if err != nil {
		a.bk.setUnknown()
		return failed("MariaDB does not answer: " + err.Error())
	}
	if err := a.lockBackup(ctx, a.BackupStepTimeout, false); err != nil {
		return failed(err.Error())
	}
	defer a.bk.lock.Unlock()
	_, err = a.cycleLocked(ctx, true, a.BackupStepTimeout)
	switch {
	case err == nil:
		l = a.bk.snapshot()
		d.note("backup: all pieces confirmed (last seq %d)", l.LastConfirmedSeq)
		d.em.Step(key, label, "done")
		return ""
	case errors.Is(err, errNeedsRestart), errors.Is(err, errBackupOff), errors.Is(err, errBackupHalted), errors.Is(err, errUploadsHeld):
		d.note("backup: %v", err)
		d.em.Step(key, label, "skipped")
		return ""
	}
	return failed(err.Error())
}

// dbConfigStep is deploy step "db_config" (7.2): skipped unless backup is
// enabled and the binary log is not active.
func (d *deployRun) dbConfigStep(ctx context.Context) {
	a := d.a
	const key, label = "db_config", "Configuring MariaDB for backup"
	l := a.bk.snapshot()
	if !l.Enabled || l.Halted != "" {
		d.em.Step(key, label, "skipped")
		return
	}
	pc, cancel := context.WithTimeout(ctx, 15*time.Second)
	s, err := a.binlogSettings(pc)
	cancel()
	if err == nil && s.ok() {
		a.bk.setActive(true)
		d.em.Step(key, label, "skipped")
		return
	}
	d.step(key, label, func() (int, error) {
		if err := a.lockBackup(ctx, a.BackupStepTimeout, true); err != nil {
			return 1, err
		}
		defer a.bk.lock.Unlock()
		defer a.bk.poke()
		if err := a.applyDBConfig(ctx, nil, d.note0); err != nil {
			a.bk.setUnknown()
			return 1, err
		}
		a.bk.setErr("")
		a.scheduleAfterFlush()
		return 0, nil
	})
}

func (d *deployRun) note0(line string) { d.logLine("agent", line) }

func (a *Agent) kickHeartbeat() {
	select {
	case a.kick <- struct{}{}:
	default:
	}
}
