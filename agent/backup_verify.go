package main

// Nightly check (protocol 9.1): per-table row counts and checksums of the shop
// database taken at one binlog position, compared by the server with the
// shadow database.
//
// THE EXPRESSION (the server must build exactly the same, see BuildVerifyTableQuery):
//
//	SELECT COUNT(*), COALESCE(BIT_XOR(CRC32(CONCAT_WS('#', <c1>, <c2>, ...))), 0) FROM `db`.`table`
//
// where <ci> is one term per column, in ORDINAL_POSITION order, every column of
// the table (generated and invisible ones too):
//
//   - binary types (binary, varbinary, tinyblob, blob, mediumblob, longblob, and
//     also bit and the spatial types): IFNULL(HEX(`col`), _utf8mb4 0x5C4E)
//   - everything else: IFNULL(CAST(`col` AS CHAR CHARACTER SET utf8mb4), _utf8mb4 0x5C4E)
//
// _utf8mb4 0x5C4E is the two characters backslash + N (the protocol's '\N'),
// spelled as a hex literal so the value does not depend on sql_mode
// NO_BACKSLASH_ESCAPES (the literal '\N' would be just N without it).
// The session must run with time_zone = '+00:00' (TIMESTAMP columns print in the
// session zone) and REPEATABLE READ. Only BASE TABLEs are checked (views skipped),
// the table list is sorted by name, tables in the answer are keyed by name.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// verifyNull is the SQL spelling of the NULL marker (backslash + N, sql_mode independent).
const verifyNull = "_utf8mb4 0x5C4E"

// VerifyColumn is one column of a table as read from information_schema.COLUMNS.
type VerifyColumn struct {
	Name     string
	DataType string // information_schema DATA_TYPE (lower case: "blob", "varchar", ...)
}

// VerifyTable is a base table with its columns in ORDINAL_POSITION order.
type VerifyTable struct {
	Name    string
	Columns []VerifyColumn
}

var verifyHexTypes = map[string]bool{
	"binary": true, "varbinary": true,
	"tinyblob": true, "blob": true, "mediumblob": true, "longblob": true,
	"bit":      true,
	"geometry": true, "point": true, "linestring": true, "polygon": true,
	"multipoint": true, "multilinestring": true, "multipolygon": true, "geometrycollection": true,
}

// BuildVerifyColumnExpr is the term of one column inside CONCAT_WS.
func BuildVerifyColumnExpr(c VerifyColumn) string {
	q := quoteIdent(c.Name)
	if verifyHexTypes[strings.ToLower(strings.TrimSpace(c.DataType))] {
		return "IFNULL(HEX(" + q + "), " + verifyNull + ")"
	}
	return "IFNULL(CAST(" + q + " AS CHAR CHARACTER SET utf8mb4), " + verifyNull + ")"
}

// BuildVerifyTableQuery is the per-table SELECT of protocol 9.1 step 2. The
// server uses the same function body for the shadow database (other db name).
func BuildVerifyTableQuery(db string, t VerifyTable) string {
	terms := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		terms[i] = BuildVerifyColumnExpr(c)
	}
	return "SELECT COUNT(*), COALESCE(BIT_XOR(CRC32(CONCAT_WS('#', " + strings.Join(terms, ", ") + "))), 0) FROM " +
		quoteIdent(db) + "." + quoteIdent(t.Name)
}

// BuildVerifySchemaQuery lists the columns of the base tables of db. Every row
// starts with the marker C so it can be told apart in a script's output.
func BuildVerifySchemaQuery(db string) string {
	return "SELECT 'C', c.TABLE_NAME, c.COLUMN_NAME, c.DATA_TYPE FROM information_schema.COLUMNS c " +
		"JOIN information_schema.TABLES t ON t.TABLE_SCHEMA = c.TABLE_SCHEMA AND t.TABLE_NAME = c.TABLE_NAME " +
		"WHERE c.TABLE_SCHEMA = '" + strings.ReplaceAll(db, "'", "''") + "' AND t.TABLE_TYPE = 'BASE TABLE' " +
		"ORDER BY CAST(c.TABLE_NAME AS BINARY), c.ORDINAL_POSITION"
}

// ParseVerifySchema turns rows of BuildVerifySchemaQuery (-N -B, "C\ttable\tcolumn\ttype")
// into tables sorted by name (bytewise). Rows without the C marker are ignored.
func ParseVerifySchema(lines []string) ([]VerifyTable, error) {
	idx := map[string]*VerifyTable{}
	var names []string
	for _, ln := range lines {
		f := strings.Split(ln, "\t")
		if len(f) != 4 || f[0] != "C" {
			if len(f) > 0 && f[0] == "C" {
				return nil, fmt.Errorf("unexpected schema row %q (names with tabs are not supported)", ln)
			}
			continue
		}
		if strings.Contains(ln, `\`) {
			return nil, fmt.Errorf("table or column name with a backslash is not supported: %q", ln)
		}
		t := idx[f[1]]
		if t == nil {
			t = &VerifyTable{Name: f[1]}
			idx[f[1]] = t
			names = append(names, f[1])
		}
		t.Columns = append(t.Columns, VerifyColumn{Name: f[2], DataType: f[3]})
	}
	sort.Strings(names)
	out := make([]VerifyTable, 0, len(names))
	for _, n := range names {
		out = append(out, *idx[n])
	}
	return out, nil
}

// BuildVerifyScript is the whole single-session script of 9.1. The output (-N -B) is:
//
//	line 1        SHOW MASTER STATUS row: File, Position, ...
//	"N\t<utc>"    UTC_TIMESTAMP() right after UNLOCK TABLES
//	"T\t<rows>\t<crc>"   one per table, in the given order
//	"C\t..."      the schema listing again, compared with the one the script was built from
func BuildVerifyScript(db string, tables []VerifyTable) string {
	var b strings.Builder
	w := func(s string) { b.WriteString(s); b.WriteString(";\n") }
	w("SET NAMES utf8mb4")
	w("SET SESSION time_zone = '+00:00'")
	w("SET SESSION lock_wait_timeout = 60")
	w("SET SESSION TRANSACTION ISOLATION LEVEL REPEATABLE READ")
	w("FLUSH TABLES WITH READ LOCK")
	w("START TRANSACTION WITH CONSISTENT SNAPSHOT")
	w("FLUSH BINARY LOGS")
	w("SHOW MASTER STATUS")
	w("UNLOCK TABLES")
	w("SELECT 'N', UTC_TIMESTAMP()")
	for _, t := range tables {
		q := BuildVerifyTableQuery(db, t)
		w("SELECT 'T', " + strings.TrimPrefix(q, "SELECT "))
	}
	w(BuildVerifySchemaQuery(db))
	w("COMMIT")
	return b.String()
}

// VerifyResult is the parsed output of the script.
type VerifyResult struct {
	SnapshotFile string
	TakenAt      time.Time
	Tables       map[string]VerifyCount
}

// VerifyCount is one table's fingerprint (the `tables` entries of finished.data.verify).
type VerifyCount struct {
	Rows int64  `json:"rows"`
	CRC  uint64 `json:"crc"`
}

// ParseVerifyOutput reads the script's output and checks the schema listing
// against the tables the script was built from.
func ParseVerifyOutput(lines []string, tables []VerifyTable) (*VerifyResult, error) {
	if len(lines) == 0 {
		return nil, errors.New("the verify script printed nothing (no SHOW MASTER STATUS row)")
	}
	res := &VerifyResult{Tables: map[string]VerifyCount{}}
	res.SnapshotFile = strings.TrimSpace(strings.Split(lines[0], "\t")[0])
	if !safeFileRe.MatchString(res.SnapshotFile) {
		return nil, fmt.Errorf("unexpected binlog file %q in SHOW MASTER STATUS (is the binary log on?)", lines[0])
	}
	var tRows [][]string
	var schema []string
	for _, ln := range lines[1:] {
		f := strings.Split(ln, "\t")
		switch f[0] {
		case "N":
			if len(f) == 2 {
				if t, err := time.ParseInLocation("2006-01-02 15:04:05", strings.TrimSpace(f[1]), time.UTC); err == nil {
					res.TakenAt = t
				}
			}
		case "T":
			tRows = append(tRows, f)
		case "C":
			schema = append(schema, ln)
		}
	}
	if res.TakenAt.IsZero() {
		return nil, errors.New("the verify script did not report the snapshot time")
	}
	if len(tRows) != len(tables) {
		return nil, fmt.Errorf("expected %d table result(s), got %d", len(tables), len(tRows))
	}
	for i, f := range tRows {
		if len(f) != 3 {
			return nil, fmt.Errorf("unexpected result row %q", strings.Join(f, "\t"))
		}
		rows, err1 := strconv.ParseInt(f[1], 10, 64)
		crc, err2 := strconv.ParseUint(f[2], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("unreadable result of table %s: %q", tables[i].Name, strings.Join(f, "\t"))
		}
		res.Tables[tables[i].Name] = VerifyCount{Rows: rows, CRC: crc}
	}
	after, err := ParseVerifySchema(schema)
	if err != nil {
		return nil, err
	}
	if !sameSchema(tables, after) {
		return nil, errors.New("the table structure changed while the check ran (a table or column was added, removed or changed); run the check again")
	}
	return res, nil
}

func sameSchema(a, b []VerifyTable) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || len(a[i].Columns) != len(b[i].Columns) {
			return false
		}
		for j := range a[i].Columns {
			if a[i].Columns[j] != b[i].Columns[j] {
				return false
			}
		}
	}
	return true
}

// ---- the command ----

// verifyData is finished.data.verify.
func (r *VerifyResult) data(d time.Duration) map[string]any {
	return map[string]any{
		"snapshot_file": r.SnapshotFile,
		"taken_at":      r.TakenAt.UTC().Format(time.RFC3339),
		"duration_ms":   d.Milliseconds(),
		"tables":        r.Tables,
	}
}

// runMariadb runs the mariadb client with args and stdin; stdout lines are returned.
// The caller holds the MariaDB mutex.
func (a *Agent) runMariadb(ctx context.Context, args []string, stdin string) ([]string, error) {
	var out, errs []string
	spec := CmdSpec{Name: a.P.mariadbBin(), Args: append([]string{"--default-character-set=utf8mb4", "-N", "-B"}, args...)}
	if stdin != "" {
		spec.Stdin = strings.NewReader(stdin)
	}
	code, err := a.Runner.Run(ctx, spec, func(stream, line string) {
		if stream == "stdout" {
			out = append(out, line)
		} else if len(errs) < 5 {
			errs = append(errs, line)
		}
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errors.New("mariadb timed out")
		}
		return nil, fmt.Errorf("mariadb: %w", err)
	}
	if code != 0 {
		msg := strings.Join(errs, "; ")
		if msg == "" {
			msg = fmt.Sprintf("exit status %d", code)
		}
		return nil, errors.New("mariadb failed: " + msg)
	}
	return out, nil
}

func (a *Agent) cmdVerify(ctx context.Context, em *Emitter) Finish {
	b := a.bk
	fail := func(format string, args ...any) Finish {
		return Finish{Status: "failed", ExitCode: 1, Message: fmt.Sprintf(format, args...)}
	}
	if err := a.lockBackup(ctx, a.BackupStepTimeout, true); err != nil {
		return fail("%v", err)
	}
	defer b.lock.Unlock()
	defer b.poke()
	l := b.snapshot()
	switch {
	case !l.Enabled:
		return fail("backup is disabled; the check needs an active backup")
	case l.Halted != "":
		return fail("%v", errBackupHalted)
	case l.HoldEpoch != "":
		return fail("%v", errUploadsHeld)
	}
	name, err := a.dbName()
	if err != nil {
		return fail("%v", err)
	}
	timeout := a.VerifyTimeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	rel, err := a.dbAcquire(c)
	if err != nil {
		return fail("MariaDB is busy: %v", err)
	}
	defer rel()
	start := time.Now()
	lines, err := a.runMariadb(c, []string{"-e", BuildVerifySchemaQuery(name)}, "")
	if err != nil {
		return fail("reading the table list: %v", err)
	}
	tables, err := ParseVerifySchema(lines)
	if err != nil {
		return fail("%v", err)
	}
	em.Log("agent", fmt.Sprintf("verify: %d table(s) in %s; taking the snapshot", len(tables), name))
	lines, err = a.runMariadb(c, nil, BuildVerifyScript(name, tables))
	if err != nil {
		return fail("verify script: %v", err)
	}
	res, err := ParseVerifyOutput(lines, tables)
	if err != nil {
		return fail("%v", err)
	}
	took := time.Since(start)
	em.Log("agent", fmt.Sprintf("verify: snapshot at %s taken %s, %d table(s) read in %s", res.SnapshotFile, res.TakenAt.Format(time.RFC3339), len(tables), took.Round(time.Millisecond)))
	// the file closed by the FLUSH becomes a piece at once (9.1 step 3)
	b.nextRun = time.Time{}
	a.noteLastVerify(&lastVerify{At: res.TakenAt.UTC().Format(time.RFC3339), Status: "waiting_shadow"}, false)
	return Finish{Status: "succeeded", Message: fmt.Sprintf("snapshot at %s, %d table(s)", res.SnapshotFile, len(tables)), Verify: res.data(took)}
}
