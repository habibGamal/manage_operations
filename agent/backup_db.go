package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	cnfFileName    = "turbo-backup.cnf"
	defaultBinDir  = "/var/lib/mysql"
	defaultDBName  = "turbo_db"
	sqlTimeout     = 60 * time.Second
	restartTimeout = 3 * time.Minute
)

var dbNameRe = regexp.MustCompile(`^[A-Za-z0-9_$-]{1,64}$`)

func (p Paths) mariadbBin() string {
	if p.MariaDB != "" {
		return p.MariaDB
	}
	return defaultMariaDB
}

func (p Paths) myCnfDir() string {
	if p.MyCnfDir != "" {
		return p.MyCnfDir
	}
	return defaultMyCnf
}

func (p Paths) dbRestart() string {
	if p.DBRestart != "" {
		return p.DBRestart
	}
	return defaultDBRestart
}

// dbName is DB_DATABASE of the POS .env (turbo_db when the file has none).
func (a *Agent) dbName() (string, error) {
	env, _ := readEnvFile(a.P.EnvFile())
	name := env["DB_DATABASE"]
	if name == "" {
		name = defaultDBName
	}
	if !dbNameRe.MatchString(name) {
		return "", fmt.Errorf("DB_DATABASE %q is not a plain database name", name)
	}
	return name, nil
}

// myCnfContent is the settings file of protocol 7.2.
func myCnfContent(dbName, binlogDir string) string {
	return "[mariadb]\n" +
		"server_id = 1\n" +
		"log_bin = " + strings.TrimRight(binlogDir, "/") + "/binlog\n" +
		"binlog_format = ROW\n" +
		"sync_binlog = 1\n" +
		"binlog_do_db = " + dbName + "\n" +
		"max_binlog_size = 64M\n" +
		"binlog_expire_logs_seconds = 1209600\n"
}

// sql runs one statement through the mariadb client (root, local socket) and
// returns its stdout lines (tab separated columns, no header).
func (a *Agent) sql(ctx context.Context, query string) ([]string, error) {
	rel, err := a.dbAcquire(ctx) // never overlaps a dump (8.2)
	if err != nil {
		return nil, err
	}
	defer rel()
	return a.sqlNoLock(ctx, query)
}

// sqlNoLock is sql for callers that hold the MariaDB mutex themselves.
func (a *Agent) sqlNoLock(ctx context.Context, query string) ([]string, error) {
	c, cancel := context.WithTimeout(ctx, sqlTimeout)
	defer cancel()
	var out, errs []string
	code, err := a.Runner.Run(c, CmdSpec{Name: a.P.mariadbBin(), Args: []string{"-N", "-B", "-e", query}}, func(stream, line string) {
		if stream == "stdout" {
			out = append(out, line)
		} else if len(errs) < 5 {
			errs = append(errs, line)
		}
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("mariadb %q timed out", firstWord(query))
		}
		return nil, fmt.Errorf("mariadb: %w", err)
	}
	if code != 0 {
		msg := strings.Join(errs, "; ")
		if msg == "" {
			msg = fmt.Sprintf("exit status %d", code)
		}
		return nil, fmt.Errorf("mariadb %q failed: %s", firstWord(query), msg)
	}
	return out, nil
}

func firstWord(q string) string {
	f := strings.Fields(q)
	if len(f) == 0 {
		return ""
	}
	if len(f) > 2 {
		return strings.Join(f[:3], " ")
	}
	return strings.Join(f, " ")
}

// binlogSettings is the answer of the verify query.
type binlogSettings struct {
	LogBin, Format, SyncBinlog string
}

func (s binlogSettings) ok() bool {
	return s.LogBin == "1" && strings.EqualFold(s.Format, "ROW") && s.SyncBinlog == "1"
}

func (s binlogSettings) String() string {
	return fmt.Sprintf("log_bin=%s binlog_format=%s sync_binlog=%s", s.LogBin, s.Format, s.SyncBinlog)
}

const verifyQuery = "SELECT @@log_bin, @@binlog_format, @@sync_binlog"

func (a *Agent) binlogSettings(ctx context.Context) (binlogSettings, error) {
	lines, err := a.sql(ctx, verifyQuery)
	if err != nil {
		return binlogSettings{}, err
	}
	if len(lines) == 0 {
		return binlogSettings{}, errors.New("empty answer to " + verifyQuery)
	}
	f := strings.Split(lines[0], "\t")
	for len(f) < 3 {
		f = append(f, "")
	}
	return binlogSettings{strings.TrimSpace(f[0]), strings.TrimSpace(f[1]), strings.TrimSpace(f[2])}, nil
}

// parseBinaryLogs reads `SHOW BINARY LOGS` (-N -B): name, size[, ...].
func parseBinaryLogs(lines []string) []binlogFile {
	var out []binlogFile
	for _, ln := range lines {
		f := strings.Split(strings.TrimSpace(ln), "\t")
		name := strings.TrimSpace(f[0])
		if name == "" {
			continue
		}
		bf := binlogFile{Name: name}
		if len(f) > 1 {
			bf.Size, _ = strconv.ParseInt(strings.TrimSpace(f[1]), 10, 64)
		}
		out = append(out, bf)
	}
	return out
}

var (
	gtidListRe  = regexp.MustCompile(`\[[^\]]*\]`)
	safeFileRe  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,200}$`)
	gtidInnerRe = regexp.MustCompile(`^\d+-\d+-\d+$`)
)

// parseGtidList finds the Gtid_list event in `SHOW BINLOG EVENTS ... LIMIT 5`
// (-N -B, columns Log_name Pos Event_type Server_id End_log_pos Info) and
// returns its list as "[0-1-88213]", "[]" or "[0-1-5,1-2-9]" with all
// whitespace removed. It tolerates a differently formatted Info (spaces
// instead of tabs, missing brackets).
func parseGtidList(lines []string) (string, error) {
	for _, ln := range lines {
		if !strings.Contains(strings.ToLower(ln), "gtid_list") {
			continue
		}
		info := ""
		f := strings.Split(ln, "\t")
		for i, col := range f {
			if strings.EqualFold(strings.TrimSpace(col), "Gtid_list") && i+3 < len(f) {
				info = strings.Join(f[i+3:], " ")
				break
			}
		}
		if info == "" {
			idx := strings.Index(strings.ToLower(ln), "gtid_list")
			info = ln[idx+len("gtid_list"):]
		}
		if m := gtidListRe.FindString(info); m != "" {
			return stripSpace(m), nil
		}
		// no brackets: "0-1-88213" or "0-1-5, 1-2-9", or only numeric columns for an empty list
		if toks := gtidTokens(info); toks != "" {
			return "[" + toks + "]", nil
		}
		if strings.Trim(info, "0123456789 \t") == "" {
			return "[]", nil
		}
		return "", fmt.Errorf("unreadable Gtid_list info %q", strings.TrimSpace(info))
	}
	return "", errors.New("no Gtid_list event in the first events of the binlog file")
}

// gtidTokens joins the "domain-server-seq" tokens found in s with commas.
func gtidTokens(s string) string {
	var keep []string
	for _, t := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		if gtidInnerRe.MatchString(t) {
			keep = append(keep, t)
		}
	}
	return strings.Join(keep, ",")
}

func stripSpace(s string) string {
	return strings.Join(strings.Fields(s), "")
}

// ---- binary log operations (run with the backup lock held) ----

func (a *Agent) showBinaryLogs(ctx context.Context) ([]binlogFile, error) {
	lines, err := a.sql(ctx, "SHOW BINARY LOGS")
	if err != nil {
		return nil, err
	}
	files := parseBinaryLogs(lines)
	if len(files) == 0 {
		return nil, errors.New("SHOW BINARY LOGS returned no files")
	}
	dir, derr := a.binlogDir(ctx)
	for i := range files {
		if !safeFileRe.MatchString(files[i].Name) {
			return nil, fmt.Errorf("unexpected binlog file name %q", files[i].Name)
		}
		if derr == nil {
			if st, err := os.Stat(filepath.Join(dir, files[i].Name)); err == nil {
				files[i].MTime = st.ModTime()
				if files[i].Size == 0 {
					files[i].Size = st.Size()
				}
			}
		}
	}
	sortBinlogs(files)
	a.bk.noteBinlogs(files)
	return files, nil
}

func (a *Agent) flushBinaryLogs(ctx context.Context) error {
	_, err := a.sql(ctx, "FLUSH BINARY LOGS")
	return err
}

// binlogDir is the directory holding the binlog files: the override when
// set, else the directory of @@log_bin_basename (relative to @@datadir).
func (a *Agent) binlogDir(ctx context.Context) (string, error) {
	if a.P.BinlogDir != "" {
		return a.P.BinlogDir, nil
	}
	if d := a.bk.cachedDir(); d != "" {
		return d, nil
	}
	lines, err := a.sql(ctx, "SELECT @@log_bin_basename, @@datadir")
	if err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", errors.New("cannot determine the binlog directory")
	}
	f := strings.Split(lines[0], "\t")
	base := strings.TrimSpace(f[0])
	if base == "" || base == "NULL" {
		return "", errors.New("log_bin_basename is empty (binary log not active)")
	}
	dir := filepath.Dir(base)
	if !filepath.IsAbs(dir) && len(f) > 1 {
		dir = filepath.Join(strings.TrimSpace(f[1]), dir)
	}
	a.bk.setDir(dir)
	return dir, nil
}

// gtidListOf returns the GTID list at the start of a binlog file.
func (a *Agent) gtidListOf(ctx context.Context, file string) (string, error) {
	if !safeFileRe.MatchString(file) {
		return "", fmt.Errorf("unexpected binlog file name %q", file)
	}
	lines, err := a.sql(ctx, "SHOW BINLOG EVENTS IN '"+file+"' LIMIT 5")
	if err != nil {
		return "", err
	}
	g, err := parseGtidList(lines)
	if err != nil {
		return "", fmt.Errorf("%s: %w", file, err)
	}
	return g, nil
}

// ---- MariaDB settings (7.2) ----

// applyDBConfig writes turbo-backup.cnf, restarts MariaDB and verifies the
// binary log settings. step (may be nil) receives db_config / db_restart /
// db_verify transitions; log receives progress lines. The caller holds the
// backup lock. On success it records epoch_first_file when the epoch still
// lacks one (7.9: right after the restart that activates the binary log).
func (a *Agent) applyDBConfig(ctx context.Context, step func(key, label, status string), log func(string)) error {
	if step == nil {
		step = func(string, string, string) {}
	}
	if log == nil {
		log = func(string) {}
	}
	run := func(key, label string, fn func() error) error {
		step(key, label, "started")
		if err := fn(); err != nil {
			step(key, label, "failed")
			return fmt.Errorf("%s: %w", key, err)
		}
		step(key, label, "done")
		return nil
	}
	if err := run("db_config", "Writing MariaDB backup settings", func() error {
		name, err := a.dbName()
		if err != nil {
			return err
		}
		dir := a.P.BinlogDir
		if dir == "" {
			dir = defaultBinDir
		}
		path := filepath.Join(a.P.myCnfDir(), cnfFileName)
		if err := os.MkdirAll(a.P.myCnfDir(), 0o755); err != nil {
			return err
		}
		if err := writeFileAtomic(path, []byte(myCnfContent(name, dir)), 0o644); err != nil {
			return err
		}
		log("wrote " + path + " (binlog_do_db = " + name + ")")
		return nil
	}); err != nil {
		return err
	}
	if err := run("db_restart", "Restarting MariaDB", func() error {
		c, cancel := context.WithTimeout(ctx, restartTimeout)
		defer cancel()
		code, err := a.Runner.Run(c, CmdSpec{Name: "/bin/sh", Args: []string{"-c", a.P.dbRestart()}}, func(stream, line string) { log(line) })
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("%q exited with status %d", a.P.dbRestart(), code)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := run("db_verify", "Verifying the binary log", func() error {
		deadline := time.Now().Add(a.DBVerifyTimeout)
		for {
			s, err := a.binlogSettings(ctx)
			if err == nil {
				if s.ok() {
					log("binary log active: " + s.String())
					return nil
				}
				return fmt.Errorf("binary log settings are not in effect: %s (another config file may override turbo-backup.cnf)", s)
			}
			if ctx.Err() != nil || time.Now().After(deadline) {
				return fmt.Errorf("MariaDB does not answer after the restart: %w", err)
			}
			sleepCtx(ctx, a.DBVerifyDelay)
		}
	}); err != nil {
		return err
	}
	a.bk.setActive(true)
	if _, err := a.ensureEpochFirstFile(ctx); err != nil {
		return fmt.Errorf("binary log is active but the epoch could not start: %w", err)
	}
	return nil
}
