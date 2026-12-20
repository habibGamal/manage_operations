package main

// Full copies of the database and of the files (protocol section 8.2 - 8.5).
//
// A full copy is made in its own goroutine ("full job") so piece cycles keep
// running while it is made and uploaded. MariaDB statements of both go
// through backupState.dbSem. A copy that is not confirmed yet lives in the
// ledger (fulls_in_progress) so an upload resumes after a restart.

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	fullChunkSize   = 8 << 20 // 8.4
	dumpHeaderLines = 60      // 8.3
	kindDB          = "db"
	kindFiles       = "files"
)

var (
	errFullBusy = errors.New("a full copy is already being made or uploaded")
	errNoFiles  = errors.New("none of the files folders exist")
)

// FullTransfer is a copy that is made but not confirmed by the server yet.
type FullTransfer struct {
	LocalID    string `json:"local_id"`
	ID         string `json:"id"` // the server's id once POST /backup/fulls answered
	Kind       string `json:"kind"`
	Epoch      string `json:"epoch"`
	Path       string `json:"path"`
	Sha256     string `json:"sha256"`
	Size       int64  `json:"size"`
	RawSize    int64  `json:"raw_size"`
	ChunkSize  int64  `json:"chunk_size"`
	Chunks     int    `json:"chunks"`
	ChunksSent int    `json:"chunks_sent"`
	BinlogFile string `json:"binlog_file"`
	BinlogPos  int64  `json:"binlog_pos"`
	GtidPos    string `json:"gtid_pos"`
	MadeAt     string `json:"made_at"`
	// Default character set and collation of the shop database (db copies only), so the
	// server creates its shadow database with the same defaults (tables created later
	// without an explicit charset then match on both sides).
	DBCharset   string `json:"db_charset,omitempty"`
	DBCollation string `json:"db_collation,omitempty"`
}

// FullDone is a copy the server confirmed (kept: the last 10).
type FullDone struct {
	Kind        string `json:"kind"`
	ID          string `json:"id"`
	Epoch       string `json:"epoch"`
	MadeAt      string `json:"made_at"`
	Size        int64  `json:"size"`
	RawSize     int64  `json:"raw_size"`
	Sha256      string `json:"sha256"`
	BinlogFile  string `json:"binlog_file"`
	BinlogPos   int64  `json:"binlog_pos"`
	GtidPos     string `json:"gtid_pos"`
	CompletedAt string `json:"completed_at"`
}

func (l *Ledger) transfer(kind string) *FullTransfer {
	for i := range l.FullsInProgress {
		if l.FullsInProgress[i].Kind == kind {
			return &l.FullsInProgress[i]
		}
	}
	return nil
}

func (l *Ledger) transferByLocal(id string) *FullTransfer {
	for i := range l.FullsInProgress {
		if l.FullsInProgress[i].LocalID == id {
			return &l.FullsInProgress[i]
		}
	}
	return nil
}

// lastFull is the newest confirmed copy of a kind in an epoch.
func (l *Ledger) lastFull(kind, epoch string) *FullDone {
	for i := len(l.Fulls) - 1; i >= 0; i-- {
		if l.Fulls[i].Kind == kind && l.Fulls[i].Epoch == epoch {
			f := l.Fulls[i]
			return &f
		}
	}
	return nil
}

// addFull appends a confirmed copy and keeps the last maxFulls; the newest
// copy of each kind is never cut.
func (l *Ledger) addFull(f FullDone) {
	l.Fulls = append(l.Fulls, f)
	n := len(l.Fulls)
	if n <= maxFulls {
		return
	}
	pinned := map[int]bool{}
	for _, kind := range []string{kindDB, kindFiles} {
		for i := n - 1; i >= 0; i-- {
			if l.Fulls[i].Kind == kind {
				pinned[i] = true
				break
			}
		}
	}
	budget := maxFulls - len(pinned)
	var out []FullDone
	for i := n - 1; i >= 0; i-- {
		switch {
		case pinned[i]:
			out = append(out, l.Fulls[i])
		case budget > 0:
			out = append(out, l.Fulls[i])
			budget--
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	l.Fulls = out
}

// ---- dump header (8.3) ----

type dumpHeader struct {
	BinlogFile string
	BinlogPos  int64
	GtidPos    string // "[0-1-88301]" or "[]"
}

var (
	changeMasterRe = regexp.MustCompile(`CHANGE MASTER TO\s+MASTER_LOG_FILE='([^']*)',\s*MASTER_LOG_POS=(\d+)`)
	gtidSlavePosRe = regexp.MustCompile(`SET GLOBAL gtid_slave_pos='([^']*)'`)
	gtidValueRe    = regexp.MustCompile(`^[0-9,-]*$`)
)

// parseDumpHeader reads the CHANGE MASTER line from the first 60 lines of the
// dump (8.3). The gtid_slave_pos line is taken from those lines too; when it
// is not there, `later` (the line the stream scan found anywhere in the dump)
// is used: a real mariadb-dump prints it after the data, not at the top.
func parseDumpHeader(lines []string, later string) (dumpHeader, error) {
	var h dumpHeader
	var haveFile, haveGtid bool
	scan := func(ln string, allowFile bool) error {
		if m := changeMasterRe.FindStringSubmatch(ln); m != nil && !haveFile && allowFile {
			if !safeFileRe.MatchString(m[1]) {
				return fmt.Errorf("unexpected binlog file name %q in the dump header", m[1])
			}
			pos, err := strconv.ParseInt(m[2], 10, 64)
			if err != nil {
				return fmt.Errorf("bad MASTER_LOG_POS in the dump header: %w", err)
			}
			h.BinlogFile, h.BinlogPos, haveFile = m[1], pos, true
			return nil
		}
		if m := gtidSlavePosRe.FindStringSubmatch(ln); m != nil && !haveGtid {
			v := stripSpace(m[1])
			if !gtidValueRe.MatchString(v) {
				return fmt.Errorf("unreadable gtid_slave_pos %q in the dump", m[1])
			}
			h.GtidPos, haveGtid = "["+v+"]", true
		}
		return nil
	}
	for i, ln := range lines {
		if i >= dumpHeaderLines {
			break
		}
		if err := scan(ln, true); err != nil {
			return h, err
		}
	}
	if !haveGtid && later != "" {
		if err := scan(later, false); err != nil {
			return h, err
		}
	}
	switch {
	case !haveFile:
		return h, errors.New("the dump has no CHANGE MASTER TO line in its first 60 lines (is the binary log on?)")
	case !haveGtid:
		return h, errors.New("the dump has no gtid_slave_pos line (is the binary log on?)")
	}
	return h, nil
}

// headSink counts the raw bytes, keeps the first lines for the header, notes
// the gtid_slave_pos line wherever it is, and passes everything on to the
// gzip writer.
type headSink struct {
	w     io.Writer
	raw   int64
	lines []string
	part  []byte
	done  bool
	gtid  string // the gtid_slave_pos line, when seen
}

func (s *headSink) line(b []byte) {
	if s.gtid == "" && bytes.Contains(b, []byte("gtid_slave_pos")) && gtidSlavePosRe.Match(b) {
		s.gtid = string(b)
	}
}

func (s *headSink) Write(p []byte) (int, error) {
	s.raw += int64(len(p))
	for _, b := range p {
		if b == '\n' {
			s.line(s.part)
			if !s.done {
				s.lines = append(s.lines, string(s.part))
				if len(s.lines) >= dumpHeaderLines {
					s.done = true
				}
			}
			s.part = s.part[:0]
		} else if len(s.part) < 64*1024 {
			s.part = append(s.part, b)
		}
	}
	return s.w.Write(p)
}

// ---- chunking math (8.4) ----

func chunkCount(size, chunkSize int64) int {
	if size <= 0 || chunkSize <= 0 {
		return 0
	}
	return int((size + chunkSize - 1) / chunkSize)
}

// chunkBounds is the offset and length of chunk n; length 0 = out of range.
func chunkBounds(n int, size, chunkSize int64) (off, length int64) {
	off = int64(n) * chunkSize
	if n < 0 || off >= size {
		return 0, 0
	}
	length = chunkSize
	if off+length > size {
		length = size - off
	}
	return off, length
}

// ---- scheduling (8.2) ----

// nextFullTime is the first moment a db copy made at `made` is due again: it
// is older than `days`, and the clock is at or after `hour` (local) -- the
// first cycle on that day at or after full_hour.
func nextFullTime(made time.Time, days, hour int, loc *time.Location) time.Time {
	t0 := made.Add(time.Duration(clampFullEvery(days)) * 24 * time.Hour).In(loc)
	if t0.Hour() >= clampFullHour(hour) {
		return t0
	}
	return time.Date(t0.Year(), t0.Month(), t0.Day(), clampFullHour(hour), 0, 0, 0, loc)
}

// nextFullAt is the heartbeat's next_full_at: now while the epoch has no
// completed db copy yet.
func nextFullAt(l *Ledger, now time.Time, loc *time.Location) time.Time {
	last := l.lastFull(kindDB, l.Epoch)
	if last == nil {
		return now
	}
	made, err := time.Parse(time.RFC3339, last.MadeAt)
	if err != nil {
		return now
	}
	if t := nextFullTime(made, l.FullEveryDays, l.FullHour, loc); t.After(now) {
		return t
	}
	return now
}

// planFull decides what to start now. kinds is empty when nothing is due.
// resume = unfinished copies of this epoch are continued, nothing new is made.
func planFull(l *Ledger, now time.Time, loc *time.Location, active bool) (kinds []string, resume bool) {
	if !active || !l.Enabled || l.Halted != "" || l.HoldEpoch != "" || l.EpochFirstFile == "" || l.Epoch == "" {
		return nil, false
	}
	for _, k := range []string{kindDB, kindFiles} {
		if t := l.transfer(k); t != nil && t.Epoch == l.Epoch {
			kinds = append(kinds, k)
		}
	}
	if len(kinds) > 0 {
		return kinds, true
	}
	last := l.lastFull(kindDB, l.Epoch)
	due := last == nil
	if !due {
		if made, err := time.Parse(time.RFC3339, last.MadeAt); err == nil {
			due = !now.Before(nextFullTime(made, l.FullEveryDays, l.FullHour, loc))
		} else {
			due = true
		}
	}
	switch {
	case due:
		return []string{kindDB, kindFiles}, false
	case l.FilesPending:
		return []string{kindFiles}, false
	}
	return nil, false
}

// ---- progress (8.5 full_upload) ----

type fullProgress struct {
	kind   string
	chunks int
	size   int64
	start  atomic.Int64 // unix nanos of the current attempt
	base   atomic.Int64 // bytes already on the server at its start
	done   atomic.Int64 // bytes of confirmed chunks
	cur    atomic.Int64 // bytes of the chunk in flight
	chunk  atomic.Int32
	id     atomic.Value // string
}

func (p *fullProgress) snapshot() map[string]any {
	sent := p.done.Load() + p.cur.Load()
	pct := 0
	if p.size > 0 {
		pct = int(sent * 100 / p.size)
	}
	kbps := 0
	if el := time.Since(time.Unix(0, p.start.Load())).Seconds(); el > 0 && sent > p.base.Load() {
		kbps = int(float64(sent-p.base.Load()) * 8 / 1000 / el)
	}
	id, _ := p.id.Load().(string)
	return map[string]any{"kind": p.kind, "id": id, "chunk": int(p.chunk.Load()), "chunks": p.chunks, "percent": pct, "kbps": kbps}
}

func (b *backupState) fullProgressNow() map[string]any {
	b.mu.Lock()
	p := b.fullUp
	b.mu.Unlock()
	if p == nil {
		return nil
	}
	return p.snapshot()
}

type countReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c countReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n.Add(int64(n))
	return n, err
}

// ---- making the copies (8.3) ----

func (a *Agent) newFullPath(id, ext string) string {
	return filepath.Join(a.P.FullTmpDir(), "full-"+id+ext)
}

// withDB runs fn while no other MariaDB statement of the agent runs.
func (a *Agent) withDB(ctx context.Context, fn func() error) error {
	rel, err := a.dbAcquire(ctx)
	if err != nil {
		return err
	}
	defer rel()
	return fn()
}

// dbAcquire waits for the MariaDB mutex (or ctx).
func (a *Agent) dbAcquire(ctx context.Context) (func(), error) {
	select {
	case a.bk.dbSem <- struct{}{}:
		return func() { <-a.bk.dbSem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type madeCopy struct {
	path      string
	sha       string
	size, raw int64
	hdr       dumpHeader
	madeAt    time.Time
}

var fullDumpArgs = []string{"--single-transaction", "--flush-logs", "--master-data=2", "--gtid",
	"--routines", "--triggers", "--events", "--hex-blob", "--default-character-set=utf8mb4"}

var safetyDumpArgs = []string{"--single-transaction", "--routines", "--triggers", "--events",
	"--hex-blob", "--default-character-set=utf8mb4"}

// dumpToFile pipes mariadb-dump through gzip into dest (written as dest.part,
// renamed when complete). With header it also parses the CHANGE MASTER and
// gtid lines (full copies); the safety dump of a restore has none.
func (a *Agent) dumpToFile(ctx context.Context, db, dest string, flags []string, header bool) (*madeCopy, error) {
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return nil, err
	}
	part := dest + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	gw := gzip.NewWriter(io.MultiWriter(f, h))
	sink := &headSink{w: gw}
	var errs []string
	made := time.Now()
	var code int
	runErr := a.withDB(ctx, func() error {
		var rerr error
		code, rerr = a.Runner.Run(ctx, CmdSpec{Name: a.P.dumpBin(), Args: append(append([]string(nil), flags...), db), Stdout: sink},
			func(stream, line string) {
				if len(errs) < 5 && strings.TrimSpace(line) != "" {
					errs = append(errs, line)
				}
			})
		return rerr
	})
	cerr := gw.Close()
	st, serr := f.Stat()
	if e := f.Close(); cerr == nil {
		cerr = e
	}
	fail := func(err error) (*madeCopy, error) {
		os.Remove(part)
		return nil, err
	}
	switch {
	case runErr != nil:
		return fail(fmt.Errorf("mariadb-dump: %w", urlErrShort(runErr)))
	case code != 0:
		msg := strings.Join(errs, "; ")
		if msg == "" {
			msg = fmt.Sprintf("exit status %d", code)
		}
		return fail(fmt.Errorf("mariadb-dump failed: %s", msg))
	case cerr != nil:
		return fail(cerr)
	case serr != nil:
		return fail(serr)
	}
	mc := &madeCopy{path: dest, sha: hex.EncodeToString(h.Sum(nil)), size: st.Size(), raw: sink.raw, madeAt: made}
	if header {
		sink.line(sink.part) // a last line without newline
		lines := sink.lines
		if !sink.done && len(sink.part) > 0 {
			lines = append(lines, string(sink.part))
		}
		hd, err := parseDumpHeader(lines, sink.gtid)
		if err != nil {
			return fail(err)
		}
		mc.hdr = hd
	}
	if err := os.Rename(part, dest); err != nil {
		return fail(err)
	}
	return mc, nil
}

// tarFiles packs storage/app and storage/logs/shifts of the Laravel folder
// (missing folders are skipped; none at all = errNoFiles).
func (a *Agent) tarFiles(ctx context.Context, dest string) (*madeCopy, error) {
	var dirs []string
	for _, d := range []string{"storage/app", "storage/logs/shifts"} {
		if st, err := os.Stat(filepath.Join(a.P.LaravelDir(), d)); err == nil && st.IsDir() {
			dirs = append(dirs, d)
		}
	}
	if len(dirs) == 0 {
		return nil, errNoFiles
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return nil, err
	}
	part := dest + ".part"
	made := time.Now()
	var errs []string
	changed := false
	code, err := a.Runner.Run(ctx, CmdSpec{Name: "tar", Args: append([]string{"-czf", part, "-C", a.P.LaravelDir()}, dirs...)}, func(stream, line string) {
		if strings.Contains(line, "file changed as we read it") || strings.Contains(line, "file removed before we read it") {
			changed = true
		}
		if len(errs) < 5 {
			errs = append(errs, line)
		}
	})
	if err == nil && code == 1 && changed {
		code = 0 // logs of an open shift grow while we read them
	}
	if err != nil || code != 0 {
		os.Remove(part)
		if err != nil {
			return nil, fmt.Errorf("tar: %w", urlErrShort(err))
		}
		return nil, fmt.Errorf("tar failed (exit %d): %s", code, strings.Join(errs, "; "))
	}
	sha, size, err := hashFile(part)
	if err != nil {
		os.Remove(part)
		return nil, err
	}
	if err := os.Rename(part, dest); err != nil {
		os.Remove(part)
		return nil, err
	}
	return &madeCopy{path: dest, sha: sha, size: size, madeAt: made}, nil
}

func hashFile(path string) (sum string, size int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// ---- ledger helpers ----

func (a *Agent) putTransfer(t FullTransfer) error {
	return a.bk.update(func(l *Ledger) {
		for i := range l.FullsInProgress {
			if l.FullsInProgress[i].LocalID == t.LocalID {
				l.FullsInProgress[i] = t
				return
			}
		}
		l.FullsInProgress = append(l.FullsInProgress, t)
	})
}

func (a *Agent) editTransfer(localID string, fn func(t *FullTransfer)) {
	if err := a.bk.update(func(l *Ledger) {
		if t := l.transferByLocal(localID); t != nil {
			fn(t)
		}
	}); err != nil {
		a.Log.Errorf("backup: cannot save the ledger: %v", err)
	}
}

// dropTransfer forgets an unfinished copy and deletes its temp file.
func (a *Agent) dropTransfer(localID string) {
	var path string
	if err := a.bk.update(func(l *Ledger) {
		var keep []FullTransfer
		for _, t := range l.FullsInProgress {
			if t.LocalID == localID {
				path = t.Path
				continue
			}
			keep = append(keep, t)
		}
		l.FullsInProgress = keep
	}); err != nil {
		a.Log.Errorf("backup: cannot save the ledger: %v", err)
	}
	if path != "" {
		os.Remove(path)
	}
}

// dropStaleFulls removes unfinished copies of an earlier epoch, or all of
// them while backup is off, together with their temp files.
func (a *Agent) dropStaleFulls() {
	l := a.bk.snapshot()
	for _, t := range l.FullsInProgress {
		if !l.Enabled || t.Epoch != l.Epoch {
			a.Log.Infof("backup: dropping the unfinished %s copy of epoch %s", t.Kind, t.Epoch)
			a.dropTransfer(t.LocalID)
		}
	}
}

// cleanFullTmp deletes files in the tmp dir no unfinished copy refers to.
func (a *Agent) cleanFullTmp() {
	l := a.bk.snapshot()
	refs := map[string]bool{}
	for _, t := range l.FullsInProgress {
		refs[filepath.Base(t.Path)] = true
	}
	ents, err := os.ReadDir(a.P.FullTmpDir())
	if err != nil {
		return
	}
	for _, e := range ents {
		name := e.Name()
		switch {
		case strings.HasPrefix(name, "restore-"):
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) < 3*24*time.Hour {
				continue // a restore download may still be resumed
			}
		case refs[name]:
			continue
		}
		os.Remove(filepath.Join(a.P.FullTmpDir(), name))
	}
}

// ---- the job ----

// fullStart is what a job tells a waiting command when the first copy has
// been made and its upload starts.
type fullStart struct {
	kind    string
	size    int64
	chunks  int
	skipped string
	err     error
}

type fullJob struct {
	kinds   []string
	fresh   bool // make new copies (do not resume unfinished ones)
	started chan fullStart
}

func (j *fullJob) signal(s fullStart) {
	select {
	case j.started <- s:
	default:
	}
}

// startFullJob launches the job goroutine; errFullBusy when one is running.
func (a *Agent) startFullJob(ctx context.Context, kinds []string, fresh bool) (*fullJob, error) {
	b := a.bk
	b.mu.Lock()
	if b.fullRunning {
		b.mu.Unlock()
		return nil, errFullBusy
	}
	jc, cancel := context.WithCancel(ctx)
	b.fullRunning, b.fullCancel, b.fullDone = true, cancel, make(chan struct{})
	done := b.fullDone
	b.mu.Unlock()
	job := &fullJob{kinds: kinds, fresh: fresh, started: make(chan fullStart, 1)}
	b.fullWG.Add(1)
	go func() {
		defer b.fullWG.Done()
		a.runFullJob(jc, job)
		cancel()
		b.mu.Lock()
		b.fullRunning, b.fullCancel, b.fullUp = false, nil, nil
		b.mu.Unlock()
		close(done)
		a.kickHeartbeat()
		b.poke()
	}()
	return job, nil
}

// cancelFull stops a running job and waits for it (up to wait).
func (a *Agent) cancelFull(wait time.Duration) {
	b := a.bk
	b.mu.Lock()
	cancel, done := b.fullCancel, b.fullDone
	running := b.fullRunning
	b.mu.Unlock()
	if !running {
		return
	}
	if cancel != nil {
		cancel()
	}
	if wait > 0 && done != nil {
		select {
		case <-done:
		case <-time.After(wait):
		}
	}
}

func (a *Agent) runFullJob(ctx context.Context, job *fullJob) {
	b := a.bk
	epoch := b.snapshot().Epoch
	if !job.fresh {
		a.Log.Infof("backup: resuming the unfinished full copy upload(s): %v", job.kinds)
	} else {
		a.Log.Infof("backup: full copy of %v starts (epoch %s)", job.kinds, epoch)
	}
	var firstErr error
	for _, kind := range job.kinds {
		if ctx.Err() != nil {
			firstErr = ctx.Err()
			break
		}
		err := a.fullKind(ctx, job, kind, epoch)
		if errors.Is(err, errNoFiles) {
			a.Log.Infof("backup: no files copy: %v", err)
			_ = b.update(func(l *Ledger) { l.FilesPending = false })
			job.signal(fullStart{kind: kind, skipped: err.Error()})
			continue
		}
		if err != nil {
			firstErr = err
			break
		}
	}
	job.signal(fullStart{err: firstErr}) // no-op when the first copy signalled already
	b.mu.Lock()
	switch {
	case firstErr == nil:
		b.fullErr = ""
		b.nextFullTry = time.Time{}
		b.fullBo.Reset()
	case errors.Is(firstErr, context.Canceled):
		// shutdown, a new epoch or a command stopped it: not an error
	default:
		d := b.fullBo.Next()
		if d < a.BackupRecheck {
			d = a.BackupRecheck
		}
		b.nextFullTry = time.Now().Add(d)
		b.fullErr = "full copy: " + firstErr.Error()
		a.Log.Warnf("backup: full copy failed: %v (retry in %s)", firstErr, d.Round(time.Millisecond))
	}
	b.mu.Unlock()
}

// fullKind makes (or resumes) and uploads the copy of one kind.
func (a *Agent) fullKind(ctx context.Context, job *fullJob, kind, epoch string) error {
	l := a.bk.snapshot()
	if t := l.transfer(kind); t != nil {
		if !job.fresh && t.Epoch == epoch {
			if _, err := os.Stat(t.Path); err == nil {
				job.signal(fullStart{kind: kind, size: t.Size, chunks: t.Chunks})
				return a.uploadFull(ctx, t.LocalID)
			}
			a.Log.Warnf("backup: the temp file of the unfinished %s copy is gone; making a new one", kind)
		}
		a.dropTransfer(t.LocalID) // a new copy of the same kind starts
	}
	if kind == kindFiles {
		_ = a.bk.update(func(l *Ledger) { l.FilesPending = true })
	}
	id := newNonce()
	var mc *madeCopy
	var err error
	var charset, collation string
	switch kind {
	case kindDB:
		var db string
		if db, err = a.dbName(); err != nil {
			return err
		}
		mc, err = a.dumpToFile(ctx, db, a.newFullPath(id, ".sql.gz"), fullDumpArgs, true)
		if err == nil {
			charset, collation = a.dbDefaults(ctx, db)
		}
	default:
		mc, err = a.tarFiles(ctx, a.newFullPath(id, ".tar.gz"))
	}
	if err != nil {
		return err
	}
	if mc.size <= 0 {
		os.Remove(mc.path)
		return fmt.Errorf("the %s copy is empty", kind)
	}
	cs := a.FullChunkSize
	if cs <= 0 {
		cs = fullChunkSize
	}
	t := FullTransfer{
		LocalID: id, Kind: kind, Epoch: epoch, Path: mc.path, Sha256: mc.sha, Size: mc.size, RawSize: mc.raw,
		ChunkSize: cs, Chunks: chunkCount(mc.size, cs), BinlogFile: mc.hdr.BinlogFile, BinlogPos: mc.hdr.BinlogPos,
		GtidPos: mc.hdr.GtidPos, MadeAt: mc.madeAt.UTC().Format(time.RFC3339),
		DBCharset: charset, DBCollation: collation,
	}
	if err := a.putTransfer(t); err != nil {
		os.Remove(mc.path)
		return fmt.Errorf("cannot save the ledger: %w", err)
	}
	a.Log.Infof("backup: %s copy made (%d bytes, %d chunks, sha %.12s, %s %d)", kind, mc.size, t.Chunks, mc.sha, t.BinlogFile, t.BinlogPos)
	job.signal(fullStart{kind: kind, size: t.Size, chunks: t.Chunks})
	return a.uploadFull(ctx, id)
}

// ---- upload (8.4) ----

// fullFatal ends the upload of a copy; the copy is already dropped.
type fullFatal struct{ msg string }

func (e *fullFatal) Error() string { return e.msg }

var errFullRetryNow = errors.New("retry now")

// fullReq is one request of the copy protocol; a 401 re-enrolls once.
func (a *Agent) fullReq(ctx context.Context, method, path, ctype string, body []byte, hdr map[string]string, cnt *atomic.Int64) (int, []byte, error) {
	c, cancel := context.WithTimeout(ctx, a.UploadTimeout)
	defer cancel()
	once := func() (int, []byte, error) {
		a.mu.Lock()
		base, key := a.baseURL(), ""
		if a.cfg != nil {
			key = a.cfg.AgentKey
		}
		a.mu.Unlock()
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
			if cnt != nil {
				cnt.Store(0)
				rd = countReader{rd, cnt}
			}
		}
		req, err := http.NewRequestWithContext(c, method, base+path, rd)
		if err != nil {
			return 0, nil, err
		}
		if body != nil {
			req.ContentLength = int64(len(body))
			req.Header.Set("Content-Type", ctype)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("X-Agent-Version", a.Version)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := a.uploadClient().Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, raw, nil
	}
	key := a.agentKey()
	st, raw, err := once()
	if err == nil && st == http.StatusUnauthorized {
		if rerr := a.reenroll(c, key); rerr != nil {
			return st, raw, rerr
		}
		return once()
	}
	return st, raw, err
}

type fullAnswer struct {
	ID             string `json:"id"`
	Status         string `json:"status"`
	ReceivedChunks []int  `json:"received_chunks"`
	Error          string `json:"error"`
	Missing        []int  `json:"missing"`
	ReceivedAt     string `json:"received_at"`
}

func parseFullAnswer(raw []byte) fullAnswer {
	var f fullAnswer
	_ = json.Unmarshal(raw, &f)
	return f
}

// uploadFull sends one unfinished copy until the server confirms it. It
// retries with backoff; after FullMaxFails failures in a row it gives up but
// keeps the copy so the scheduler resumes it later.
func (a *Agent) uploadFull(ctx context.Context, localID string) error {
	t := a.bk.snapshot().transferByLocal(localID)
	if t == nil {
		return nil
	}
	prog := &fullProgress{kind: t.Kind, chunks: t.Chunks, size: t.Size}
	prog.start.Store(time.Now().UnixNano())
	prog.id.Store(orStr(t.ID, t.LocalID))
	a.bk.mu.Lock()
	a.bk.fullUp = prog
	a.bk.mu.Unlock()
	a.kickHeartbeat()
	bo := a.newBackoff()
	fails := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := a.uploadFullPass(ctx, localID, prog)
		if err == nil {
			return nil
		}
		var fatal *fullFatal
		if errors.As(err, &fatal) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errFullRetryNow) {
			continue
		}
		fails++
		if a.FullMaxFails > 0 && fails >= a.FullMaxFails {
			return fmt.Errorf("upload of the %s copy keeps failing (the copy is kept and resumed later): %w", t.Kind, err)
		}
		d := bo.Next()
		a.Log.Warnf("backup: full copy upload: %v (retry in %s)", urlErrShort(err), d.Round(time.Millisecond))
		sleepCtx(ctx, d)
	}
}

func (a *Agent) fatalFull(localID, format string, args ...any) error {
	a.dropTransfer(localID)
	return &fullFatal{msg: fmt.Sprintf(format, args...)}
}

// uploadFullPass: register or ask for the status, send the missing chunks,
// complete. A non-fatal error means "try again" (the next pass asks the
// server what it has).
func (a *Agent) uploadFullPass(ctx context.Context, localID string, prog *fullProgress) error {
	l := a.bk.snapshot()
	t := l.transferByLocal(localID)
	if t == nil {
		return &fullFatal{msg: "the unfinished copy is gone from the ledger"}
	}
	tr := *t
	if !l.Enabled || tr.Epoch != l.Epoch {
		return a.fatalFull(localID, "the epoch changed during the upload (the %s copy of epoch %s is dropped)", tr.Kind, tr.Epoch)
	}
	if _, err := os.Stat(tr.Path); err != nil {
		return a.fatalFull(localID, "the temp file of the %s copy is gone (a new copy will be made)", tr.Kind)
	}

	var ans fullAnswer
	if tr.ID == "" {
		body, _ := json.Marshal(map[string]any{
			"epoch": tr.Epoch, "kind": tr.Kind, "size": tr.Size, "sha256": tr.Sha256, "chunk_size": tr.ChunkSize,
			"chunks": tr.Chunks, "raw_size": tr.RawSize, "binlog_file": tr.BinlogFile, "binlog_pos": tr.BinlogPos,
			"gtid_pos": tr.GtidPos, "made_at": tr.MadeAt,
			"db_charset": tr.DBCharset, "db_collation": tr.DBCollation,
		})
		st, raw, err := a.fullReq(ctx, http.MethodPost, "/backup/fulls", "application/json", body, nil, nil)
		if err != nil {
			return err
		}
		ans = parseFullAnswer(raw)
		switch {
		case st == http.StatusOK || st == http.StatusCreated:
			if ans.ID == "" {
				return errors.New("POST /backup/fulls: the answer has no id")
			}
			tr.ID = ans.ID
			a.editTransfer(localID, func(t *FullTransfer) { t.ID = ans.ID })
		case st == http.StatusConflict && ans.Error == "wrong_epoch":
			return a.fatalFull(localID, "wrong_epoch: the server's epoch differs; the %s copy is dropped", tr.Kind)
		case st >= 400 && st < 500 && st != http.StatusUnauthorized && st != http.StatusRequestTimeout && st != http.StatusTooManyRequests:
			return a.fatalFull(localID, "POST /backup/fulls: HTTP %d %s", st, orStr(ans.Error, "refused"))
		default:
			return fmt.Errorf("POST /backup/fulls: HTTP %d", st)
		}
	} else {
		st, raw, err := a.fullReq(ctx, http.MethodGet, "/backup/fulls/"+tr.ID, "", nil, nil, nil)
		if err != nil {
			return err
		}
		ans = parseFullAnswer(raw)
		switch {
		case st == http.StatusOK:
		case st == http.StatusNotFound:
			a.Log.Warnf("backup: the server does not know copy %s any more; registering it again", tr.ID)
			a.editTransfer(localID, func(t *FullTransfer) { t.ID = "" })
			return errFullRetryNow
		default:
			return fmt.Errorf("GET /backup/fulls/%s: HTTP %d", tr.ID, st)
		}
	}
	prog.id.Store(tr.ID)
	switch ans.Status {
	case "complete":
		return a.fullDone(localID, tr, ans.ReceivedAt)
	case "failed":
		return a.fatalFull(localID, "the server marked the %s copy as failed (a new copy will be made)", tr.Kind)
	}

	received := map[int]bool{}
	for _, n := range ans.ReceivedChunks {
		received[n] = true
	}
	for round := 0; round < 4; round++ {
		if err := a.sendChunks(ctx, localID, tr, received, prog); err != nil {
			return err
		}
		st, raw, err := a.fullReq(ctx, http.MethodPost, "/backup/fulls/"+tr.ID+"/complete", "application/json", []byte("{}"), nil, nil)
		if err != nil {
			return err
		}
		c := parseFullAnswer(raw)
		switch {
		case st == http.StatusOK:
			return a.fullDone(localID, tr, c.ReceivedAt)
		case st == http.StatusConflict && c.Error == "missing_chunks":
			for _, n := range c.Missing {
				delete(received, n)
			}
			continue
		case st == http.StatusUnprocessableEntity && c.Error == "sha_mismatch":
			return a.fatalFull(localID, "the server's SHA-256 of the joined %s copy differs (sha_mismatch); the copy is dropped and a new one is made at the next chance", tr.Kind)
		case st == http.StatusNotFound:
			a.editTransfer(localID, func(t *FullTransfer) { t.ID = "" })
			return errFullRetryNow
		default:
			return fmt.Errorf("POST /backup/fulls/%s/complete: HTTP %d %s", tr.ID, st, c.Error)
		}
	}
	return fmt.Errorf("the server still reports missing chunks of copy %s", tr.ID)
}

// sendChunks PUTs every chunk the server does not have.
func (a *Agent) sendChunks(ctx context.Context, localID string, tr FullTransfer, received map[int]bool, prog *fullProgress) error {
	f, err := os.Open(tr.Path)
	if err != nil {
		return a.fatalFull(localID, "cannot read the temp file of the %s copy: %v", tr.Kind, err)
	}
	defer f.Close()
	var doneBytes int64
	for n := 0; n < tr.Chunks; n++ {
		if received[n] {
			_, l := chunkBounds(n, tr.Size, tr.ChunkSize)
			doneBytes += l
		}
	}
	prog.done.Store(doneBytes)
	prog.cur.Store(0)
	prog.base.Store(doneBytes)
	prog.start.Store(time.Now().UnixNano())
	shaFails := 0
	for n := 0; n < tr.Chunks; n++ {
		if received[n] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		off, length := chunkBounds(n, tr.Size, tr.ChunkSize)
		buf := make([]byte, length)
		if _, err := f.ReadAt(buf, off); err != nil && !(errors.Is(err, io.EOF) && int64(len(buf)) == length) {
			return a.fatalFull(localID, "cannot read chunk %d of the %s copy: %v", n, tr.Kind, err)
		}
		sum := sha256.Sum256(buf)
		prog.chunk.Store(int32(n))
		for {
			st, raw, err := a.fullReq(ctx, http.MethodPut, "/backup/fulls/"+tr.ID+"/chunks/"+strconv.Itoa(n), "application/octet-stream", buf,
				map[string]string{"X-Chunk-Sha256": hex.EncodeToString(sum[:])}, &prog.cur)
			prog.cur.Store(0)
			if err != nil {
				return err
			}
			e := parseFullAnswer(raw)
			switch {
			case st == http.StatusOK:
				received[n] = true
				prog.done.Add(length)
				a.editTransfer(localID, func(t *FullTransfer) { t.ChunksSent = len(received) })
			case st == http.StatusUnprocessableEntity && e.Error == "sha_mismatch":
				shaFails++
				if shaFails > 3 {
					return fmt.Errorf("chunk %d: the server keeps answering sha_mismatch", n)
				}
				continue
			case st == http.StatusUnprocessableEntity && e.Error == "bad_chunk_size":
				return a.fatalFull(localID, "chunk %d: bad_chunk_size (agent and server disagree about the chunk size); the copy is dropped", n)
			case st == http.StatusNotFound:
				a.editTransfer(localID, func(t *FullTransfer) { t.ID = "" })
				return errFullRetryNow
			case st == http.StatusConflict && e.Error == "chunk_conflict":
				return a.fatalFull(localID, "chunk %d: chunk_conflict, the server holds a different body; the copy is dropped and a new one is made at the next chance", n)
			default:
				return fmt.Errorf("PUT chunk %d: HTTP %d %s", n, st, e.Error)
			}
			break
		}
	}
	return nil
}

// fullDone records the confirmed copy and deletes the temp file (8.3).
func (a *Agent) fullDone(localID string, t FullTransfer, receivedAt string) error {
	at := time.Now().UTC().Format(time.RFC3339)
	if _, err := time.Parse(time.RFC3339, receivedAt); err == nil {
		at = receivedAt
	}
	err := a.bk.update(func(l *Ledger) {
		var keep []FullTransfer
		for _, x := range l.FullsInProgress {
			if x.LocalID != localID {
				keep = append(keep, x)
			}
		}
		l.FullsInProgress = keep
		l.addFull(FullDone{Kind: t.Kind, ID: t.ID, Epoch: t.Epoch, MadeAt: t.MadeAt, Size: t.Size, RawSize: t.RawSize,
			Sha256: t.Sha256, BinlogFile: t.BinlogFile, BinlogPos: t.BinlogPos, GtidPos: t.GtidPos, CompletedAt: at})
		if t.Kind == kindFiles {
			l.FilesPending = false
		}
	})
	os.Remove(t.Path)
	if err != nil {
		a.Log.Errorf("backup: cannot save the ledger: %v", err)
	}
	a.Log.Infof("backup: %s copy %s confirmed (%d bytes)", t.Kind, t.ID, t.Size)
	a.kickHeartbeat()
	return nil
}

// ---- scheduler hook (8.2) ----

// maybeStartFull starts a job when one is due. The caller holds the backup lock.
func (a *Agent) maybeStartFull(ctx context.Context, now time.Time) {
	b := a.bk
	if ctx.Err() != nil || a.FullOff {
		return
	}
	a.dropStaleFulls()
	l := b.snapshot()
	b.mu.Lock()
	running, retryAt := b.fullRunning, b.nextFullTry
	active := b.binKnown && b.binActive
	b.mu.Unlock()
	if running || now.Before(retryAt) {
		return
	}
	kinds, resume := planFull(l, now, time.Local, active)
	if len(kinds) == 0 {
		return
	}
	if _, err := a.startFullJob(ctx, kinds, !resume); err != nil && !errors.Is(err, errFullBusy) {
		a.Log.Warnf("backup: cannot start the full copy: %v", err)
	}
}

// ---- backup.full_now (8.1) ----

// parseKinds reads args.kinds: missing or empty = both; db always before files.
func parseKinds(m map[string]json.RawMessage) ([]string, error) {
	raw, ok := m["kinds"]
	if !ok || strings.TrimSpace(string(raw)) == "null" {
		return []string{kindDB, kindFiles}, nil
	}
	var ks []string
	if err := json.Unmarshal(raw, &ks); err != nil {
		return nil, errors.New(`kinds must be an array like ["db","files"]`)
	}
	want := map[string]bool{}
	for _, k := range ks {
		k = strings.ToLower(strings.TrimSpace(k))
		if k != kindDB && k != kindFiles {
			return nil, fmt.Errorf("unknown kind %q (use db or files)", k)
		}
		want[k] = true
	}
	var out []string
	for _, k := range []string{kindDB, kindFiles} {
		if want[k] {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return []string{kindDB, kindFiles}, nil
	}
	return out, nil
}

func (a *Agent) cmdFullNow(ctx context.Context, args map[string]json.RawMessage, em *Emitter) Finish {
	fail := func(format string, v ...any) Finish {
		return Finish{Status: "failed", ExitCode: 1, Message: fmt.Sprintf(format, v...)}
	}
	kinds, err := parseKinds(args)
	if err != nil {
		return fail("%v", err)
	}
	b := a.bk
	if err := a.lockBackup(ctx, a.BackupStepTimeout, false); err != nil {
		return fail("%v", err)
	}
	job, ferr := func() (*fullJob, error) {
		defer b.lock.Unlock()
		l := b.snapshot()
		switch {
		case !l.Enabled:
			return nil, errBackupOff
		case l.Halted != "":
			return nil, errBackupHalted
		case l.HoldEpoch != "":
			return nil, errUploadsHeld
		}
		s, err := a.binlogSettings(ctx)
		if err != nil {
			b.setUnknown()
			return nil, fmt.Errorf("MariaDB does not answer: %w", err)
		}
		b.setActive(s.ok())
		if !s.ok() {
			return nil, fmt.Errorf("backup is not active: %w", errNeedsRestart)
		}
		if _, err := a.ensureEpochFirstFile(ctx); err != nil {
			return nil, fmt.Errorf("the epoch could not start: %w", err)
		}
		return a.startFullJob(ctx, kinds, true)
	}()
	if ferr != nil {
		return fail("%v", ferr)
	}
	em.Log("agent", fmt.Sprintf("full copy of %s requested", strings.Join(kinds, ", ")))
	var st fullStart
	select {
	case st = <-job.started:
	case <-time.After(a.FullStartWait):
		return Finish{Status: "succeeded", Message: "the dump is still being made; the full copy continues in the background (watch last_full in the heartbeat)"}
	case <-ctx.Done():
		return fail("%v", ctx.Err())
	}
	switch {
	case st.err != nil:
		return fail("the full copy failed before the upload started: %v", st.err)
	case st.skipped != "":
		return Finish{Status: "succeeded", Message: "nothing to copy: " + st.skipped}
	}
	msg := fmt.Sprintf("the %s copy is made (%d bytes, %d chunks) and its upload has started", st.kind, st.size, st.chunks)
	if len(kinds) > 1 {
		msg += "; the remaining kinds follow, one upload at a time"
	}
	return Finish{Status: "succeeded", Message: msg}
}

var charsetNameRe = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// dbDefaults returns the default character set and collation of the database, or
// empty strings when they cannot be read (the server then uses utf8mb4).
func (a *Agent) dbDefaults(ctx context.Context, db string) (string, string) {
	lines, err := a.sql(ctx, "SELECT DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = '"+db+"'")
	if err != nil || len(lines) == 0 {
		return "", ""
	}
	f := strings.Split(lines[0], "\t")
	if len(f) != 2 || !charsetNameRe.MatchString(f[0]) || !charsetNameRe.MatchString(f[1]) {
		return "", ""
	}
	return f[0], f[1]
}
