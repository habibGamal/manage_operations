package main

// backup.restore (protocol 8.8, "Restore to the shop").
//
// Steps: backup, maintenance_on, download, safety_dump, import (rollback on
// failure), maintenance_off, health. After a successful import the agent
// starts a new epoch (= this command's id) and uploads nothing until the
// server stored the finished event (ledger hold_epoch).

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const keepSafetyDumps = 3

var sha256HexRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

type restoreArgs struct {
	ID   string
	Size int64
	Sha  string
}

// rawString reads a JSON string or number as text.
func rawString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

func parseRestoreArgs(m map[string]json.RawMessage) (restoreArgs, error) {
	var r restoreArgs
	r.ID = rawString(m["restore_id"])
	if !safeID.MatchString(r.ID) {
		return r, errors.New("restore_id is missing or not a plain id")
	}
	sz, err := strconv.ParseInt(rawString(m["size"]), 10, 64)
	if err != nil || sz <= 0 {
		return r, errors.New("size must be a positive number of bytes")
	}
	r.Size = sz
	r.Sha = strings.ToLower(rawString(m["sha256"]))
	if !sha256HexRe.MatchString(r.Sha) {
		return r, errors.New("sha256 must be 64 hex characters")
	}
	return r, nil
}

// downloadRestore fetches the restore file with Range resume and checks size
// and SHA-256. It returns the path of the verified file.
func (a *Agent) downloadRestore(ctx context.Context, r restoreArgs, log func(string)) (string, error) {
	if err := os.MkdirAll(a.P.FullTmpDir(), 0o700); err != nil {
		return "", err
	}
	dest := filepath.Join(a.P.FullTmpDir(), "restore-"+r.ID+".sql.gz")
	part := dest + ".part"
	bo := a.newBackoff()
	fails := 0
	lastLog := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		have := int64(0)
		if st, err := os.Stat(part); err == nil {
			have = st.Size()
		}
		if have > r.Size {
			os.Remove(part)
			have = 0
		}
		if have < r.Size {
			err := a.downloadPass(ctx, r, part, have, func(n int64) {
				if time.Since(lastLog) > 10*time.Second {
					lastLog = time.Now()
					log(fmt.Sprintf("downloaded %d of %d bytes", n, r.Size))
				}
			})
			var fatal *fullFatal
			switch {
			case err == nil:
			case errors.As(err, &fatal):
				return "", err
			case ctx.Err() != nil:
				return "", ctx.Err()
			default:
				fails++
				if fails >= a.RestoreDLFails {
					return "", fmt.Errorf("download keeps failing: %w", err)
				}
				d := bo.Next()
				log(fmt.Sprintf("download interrupted: %v (resuming in %s)", urlErrShort(err), d.Round(time.Millisecond)))
				sleepCtx(ctx, d)
				continue
			}
			bo.Reset()
		}
		st, err := os.Stat(part)
		if err != nil || st.Size() < r.Size {
			continue // a short body: ask for the rest
		}
		sum, size, err := hashFile(part)
		if err != nil {
			return "", err
		}
		if size != r.Size || sum != r.Sha {
			os.Remove(part)
			return "", fmt.Errorf("the downloaded file does not match the command (size %d, sha256 %.12s; expected %d, %.12s)", size, sum, r.Size, r.Sha)
		}
		if err := os.Rename(part, dest); err != nil {
			return "", err
		}
		return dest, nil
	}
}

// downloadPass does one GET (with Range when have > 0) and appends to part.
func (a *Agent) downloadPass(ctx context.Context, r restoreArgs, part string, have int64, progress func(int64)) error {
	do := func() (*http.Response, error) {
		a.mu.Lock()
		base, key := a.baseURL(), ""
		if a.cfg != nil {
			key = a.cfg.AgentKey
		}
		a.mu.Unlock()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/backup/restores/"+r.ID+"/download", nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("X-Agent-Version", a.Version)
		if have > 0 {
			req.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
		}
		return a.uploadClient().Do(req)
	}
	key := a.agentKey()
	resp, err := do()
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		if rerr := a.reenroll(ctx, key); rerr != nil {
			return rerr
		}
		resp, err = do()
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusPartialContent:
		var from int64 = -1
		if cr := resp.Header.Get("Content-Range"); strings.HasPrefix(cr, "bytes ") {
			if i := strings.IndexByte(cr, '-'); i > 6 {
				from, _ = strconv.ParseInt(cr[6:i], 10, 64)
			}
		}
		if from != have {
			return fmt.Errorf("the server answered a different range (%q) than asked (from %d)", resp.Header.Get("Content-Range"), have)
		}
		flags |= os.O_APPEND
	case http.StatusOK:
		flags |= os.O_TRUNC // no range support: start again
		have = 0
	case http.StatusRequestedRangeNotSatisfiable:
		os.Remove(part)
		return errors.New("HTTP 416: the partial file did not fit; starting again")
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		msg := fmt.Sprintf("GET restore download: HTTP %d %s", resp.StatusCode, e.Error)
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout && resp.StatusCode != http.StatusTooManyRequests {
			return &fullFatal{msg: msg}
		}
		return errors.New(msg)
	}
	f, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 256*1024)
	n := have
	for {
		k, rerr := resp.Body.Read(buf)
		if k > 0 {
			if _, werr := f.Write(buf[:k]); werr != nil {
				return werr
			}
			n += int64(k)
			progress(n)
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

// ---- database reset and import ----

func quoteIdent(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

func splitLast(line string) (a, b string) {
	if i := strings.LastIndexByte(line, '\t'); i >= 0 {
		return line[:i], line[i+1:]
	}
	return line, ""
}

// dropScript builds the statements that remove every view, table, routine and
// event of the database (8.8: "drop every table and view"; routines and
// events too so the dump's CREATE statements cannot collide).
func dropScript(db string, tables, routines, events []string) string {
	var sb strings.Builder
	sb.WriteString("SET SESSION sql_log_bin=0;\nSET FOREIGN_KEY_CHECKS=0;\n")
	q := quoteIdent(db)
	for _, ln := range tables {
		name, typ := splitLast(strings.TrimRight(ln, "\r"))
		if strings.EqualFold(typ, "VIEW") {
			sb.WriteString("DROP VIEW IF EXISTS " + q + "." + quoteIdent(name) + ";\n")
		} else {
			sb.WriteString("DROP TABLE IF EXISTS " + q + "." + quoteIdent(name) + ";\n")
		}
	}
	for _, ln := range routines {
		typ, name := "", ""
		if i := strings.IndexByte(ln, '\t'); i >= 0 {
			typ, name = ln[:i], strings.TrimRight(ln[i+1:], "\r")
		}
		if strings.EqualFold(typ, "FUNCTION") {
			sb.WriteString("DROP FUNCTION IF EXISTS " + q + "." + quoteIdent(name) + ";\n")
		} else if strings.EqualFold(typ, "PROCEDURE") {
			sb.WriteString("DROP PROCEDURE IF EXISTS " + q + "." + quoteIdent(name) + ";\n")
		}
	}
	for _, ln := range events {
		sb.WriteString("DROP EVENT IF EXISTS " + q + "." + quoteIdent(strings.TrimRight(ln, "\r")) + ";\n")
	}
	return sb.String()
}

// runMariaDBScript feeds stdin to the mariadb client (optionally with a database).
func (a *Agent) runMariaDBScript(ctx context.Context, in io.Reader, db string) error {
	var args []string
	if db != "" {
		args = []string{db}
	}
	var errs []string
	code, err := a.Runner.Run(ctx, CmdSpec{Name: a.P.mariadbBin(), Args: args, Stdin: in}, func(stream, line string) {
		if stream == "stderr" && len(errs) < 5 {
			errs = append(errs, line)
		}
	})
	if err != nil {
		return fmt.Errorf("mariadb: %w", urlErrShort(err))
	}
	if code != 0 {
		msg := strings.Join(errs, "; ")
		if msg == "" {
			msg = fmt.Sprintf("exit status %d", code)
		}
		return errors.New(msg)
	}
	return nil
}

// importDump empties the database and imports a gzip'd SQL file into it,
// with the binary log switched off for the session. It holds the MariaDB mutex.
func (a *Agent) importDump(ctx context.Context, db, gzPath string, log func(string)) error {
	return a.withDB(ctx, func() error {
		tables, err := a.sqlNoLock(ctx, "SELECT TABLE_NAME, TABLE_TYPE FROM information_schema.TABLES WHERE TABLE_SCHEMA = '"+db+"'")
		if err != nil {
			return err
		}
		routines, err := a.sqlNoLock(ctx, "SELECT ROUTINE_TYPE, ROUTINE_NAME FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = '"+db+"'")
		if err != nil {
			return err
		}
		events, err := a.sqlNoLock(ctx, "SELECT EVENT_NAME FROM information_schema.EVENTS WHERE EVENT_SCHEMA = '"+db+"'")
		if err != nil {
			return err
		}
		log(fmt.Sprintf("dropping %d table(s)/view(s), %d routine(s), %d event(s) of %s", len(tables), len(routines), len(events), db))
		if err := a.runMariaDBScript(ctx, strings.NewReader(dropScript(db, tables, routines, events)), ""); err != nil {
			return fmt.Errorf("dropping the old objects: %w", err)
		}
		f, err := os.Open(gzPath)
		if err != nil {
			return err
		}
		defer f.Close()
		gr, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("%s is not a gzip file: %w", filepath.Base(gzPath), err)
		}
		defer gr.Close()
		log("importing " + filepath.Base(gzPath))
		if err := a.runMariaDBScript(ctx, io.MultiReader(strings.NewReader("SET SESSION sql_log_bin=0;\n"), gr), db); err != nil {
			return fmt.Errorf("import: %w", err)
		}
		return nil
	})
}

// pruneSafety keeps the newest keepSafetyDumps files.
func pruneSafety(dir string, keep int) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql.gz") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names) // <time>.sql.gz sorts by age
	for i := 0; i < len(names)-keep; i++ {
		os.Remove(filepath.Join(dir, names[i]))
	}
}

// releaseHold lifts the upload pause of a restore epoch once the server
// stored the command's finished event.
func (a *Agent) releaseHold(id string) {
	if a.bk.snapshot().HoldEpoch != id {
		return
	}
	if err := a.bk.update(func(l *Ledger) {
		if l.HoldEpoch == id {
			l.HoldEpoch = ""
		}
	}); err != nil {
		a.Log.Errorf("backup: cannot save the ledger: %v", err)
	}
	a.Log.Infof("backup: the server stored the restore's finished event; uploads of epoch %s may start", id)
	a.bk.poke()
	a.kickHeartbeat()
}

// releaseStaleHold runs at start: a hold whose command has no outbox file
// left was confirmed already (or can never be).
func (a *Agent) releaseStaleHold() {
	l := a.bk.snapshot()
	if l.HoldEpoch == "" {
		return
	}
	if _, err := os.Stat(filepath.Join(a.P.OutboxDir(), l.HoldEpoch+".jsonl")); err != nil {
		a.releaseHold(l.HoldEpoch)
	}
}

// ---- the command ----

func (a *Agent) cmdRestore(parent context.Context, cmd *Command, args map[string]json.RawMessage, em *Emitter) Finish {
	failed := func(format string, v ...any) Finish {
		return Finish{Status: "failed", ExitCode: 1, Message: fmt.Sprintf(format, v...)}
	}
	r, err := parseRestoreArgs(args)
	if err != nil {
		return failed("%v", err)
	}
	db, err := a.dbName()
	if err != nil {
		return failed("%v", err)
	}
	ctx, cancel := context.WithTimeout(parent, a.RestoreTimeout)
	defer cancel()
	cleanCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(parent), 5*time.Minute)
	}
	d := &deployRun{a: a, em: em}
	b := a.bk

	// A running full copy would race the import.
	a.cancelFull(time.Minute)

	// 1. backup (7.9): whatever it reports, the safety dump below keeps the old data.
	d.backupNote = d.backupStep(ctx)

	// From here on no piece cycle may run.
	if err := a.lockBackup(ctx, a.BackupStepTimeout, true); err != nil {
		return failed("cannot stop the backup cycle: %v", err)
	}
	defer b.poke()
	defer b.lock.Unlock()

	// 2. maintenance_on: a failure is noted but does not stop the restore.
	d.step("maintenance_on", "Enabling maintenance mode", func() (int, error) {
		return d.exec(ctx, a.artisan("down"), nil)
	})
	d.failures, d.exit = nil, 0

	res := a.restoreBody(ctx, cleanCtx, d, cmd, r, db)

	// 6. maintenance_off, always. 7. health.
	var post []string
	{
		c, cancel := cleanCtx()
		if !d.step("maintenance_off", "Disabling maintenance mode", func() (int, error) { return d.exec(c, a.artisan("up"), nil) }) {
			post = append(post, "maintenance_off failed (the shop may still be in maintenance mode)")
		}
		if !d.step("health", "Checking the application", func() (int, error) { return d.health(c) }) {
			post = append(post, "health check failed")
		}
		cancel()
	}
	f := res
	if f.Status == "succeeded" && len(post) > 0 {
		f.Message += "; the database is restored but " + strings.Join(post, ", ")
	}
	if d.backupNote != "" {
		f.Message += "; backup step failed before the restore: " + d.backupNote
	}
	return f
}

// restoreBody is steps download, safety_dump, import (+ rollback) and the new epoch.
func (a *Agent) restoreBody(ctx context.Context, cleanCtx func() (context.Context, context.CancelFunc), d *deployRun, cmd *Command, r restoreArgs, db string) Finish {
	em := d.em
	b := a.bk
	failed := func(format string, v ...any) Finish {
		return Finish{Status: "failed", ExitCode: 1, Message: fmt.Sprintf(format, v...)}
	}
	note := func(s string) { d.logLine("agent", s) }

	// 3. download
	var file string
	if !d.step("download", "Downloading the restore file", func() (int, error) {
		p, err := a.downloadRestore(ctx, r, note)
		file = p
		if err != nil {
			return 1, err
		}
		return 0, nil
	}) {
		msg := "download: " + d.failures[len(d.failures)-1]
		return failed("%s", msg)
	}
	defer os.Remove(file)

	// 4. safety dump of the current database
	safety := filepath.Join(a.P.RestoreSafetyDir(), time.Now().UTC().Format("20060102T150405Z")+".sql.gz")
	if !d.step("safety_dump", "Saving a safety dump of the current database", func() (int, error) {
		mc, err := a.dumpToFile(ctx, db, safety, safetyDumpArgs, false)
		if err != nil {
			return 1, err
		}
		note(fmt.Sprintf("safety dump %s (%d bytes)", safety, mc.size))
		return 0, nil
	}) {
		return failed("safety_dump: %s (the database was not touched)", d.failures[len(d.failures)-1])
	}
	pruneSafety(a.P.RestoreSafetyDir(), keepSafetyDumps)

	// 5. import
	em.Step("import", "Importing the restore file", "started")
	if err := a.importDump(ctx, db, file, note); err != nil {
		em.Step("import", "Importing the restore file", "failed")
		note("import failed: " + err.Error() + "; importing the safety dump back")
		c, cancel := cleanCtx()
		defer cancel()
		em.Step("rollback", "Restoring the safety dump", "started")
		if rerr := a.importDump(c, db, safety, note); rerr != nil {
			em.Step("rollback", "Restoring the safety dump", "failed")
			return failed("import failed (%v) and the rollback failed too (%v); the safety dump is kept at %s", err, rerr, safety)
		}
		em.Step("rollback", "Restoring the safety dump", "done")
		return failed("import failed (%v); the previous database was put back from the safety dump", err)
	}
	em.Step("import", "Importing the restore file", "done")

	// New epoch: the old pieces no longer match the database (8.8).
	epochNote := ""
	if l := b.snapshot(); l.Enabled {
		iv := l.IntervalMinutes
		if err := b.update(func(l *Ledger) { l.startEpoch(cmd.ID, iv); l.HoldEpoch = cmd.ID }); err != nil {
			a.Log.Errorf("backup: cannot save the ledger: %v", err)
		}
		b.setErr("")
		c, cancel := cleanCtx()
		if _, err := a.ensureEpochFirstFile(c); err != nil {
			a.Log.Warnf("backup: the new epoch could not start on the binary log yet: %v", err)
		}
		cancel()
		b.rescheduleNow() // the first piece follows as soon as the hold is released
		epochNote = "; new backup epoch " + cmd.ID + " started (uploads begin when the server stored this result)"
	}
	return Finish{Status: "succeeded", Message: fmt.Sprintf("database %s restored from restore %s; safety dump %s%s", db, r.ID, safety, epochNote)}
}
