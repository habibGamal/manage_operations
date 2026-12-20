package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestVerifyColumnExpr(t *testing.T) {
	cases := []struct {
		col  VerifyColumn
		want string
	}{
		{VerifyColumn{"id", "int"}, "IFNULL(CAST(`id` AS CHAR CHARACTER SET utf8mb4), _utf8mb4 0x5C4E)"},
		{VerifyColumn{"note", "varchar"}, "IFNULL(CAST(`note` AS CHAR CHARACTER SET utf8mb4), _utf8mb4 0x5C4E)"},
		{VerifyColumn{"data", "blob"}, "IFNULL(HEX(`data`), _utf8mb4 0x5C4E)"},
		{VerifyColumn{"b", "VARBINARY"}, "IFNULL(HEX(`b`), _utf8mb4 0x5C4E)"},
		{VerifyColumn{"flags", "bit"}, "IFNULL(HEX(`flags`), _utf8mb4 0x5C4E)"},
		{VerifyColumn{"we`ird", "text"}, "IFNULL(CAST(`we``ird` AS CHAR CHARACTER SET utf8mb4), _utf8mb4 0x5C4E)"},
	}
	for _, c := range cases {
		if got := BuildVerifyColumnExpr(c.col); got != c.want {
			t.Errorf("%+v:\n got %s\nwant %s", c.col, got, c.want)
		}
	}
	for _, typ := range []string{"binary", "varbinary", "tinyblob", "blob", "mediumblob", "longblob"} {
		if !strings.HasPrefix(BuildVerifyColumnExpr(VerifyColumn{"c", typ}), "IFNULL(HEX(") {
			t.Errorf("%s must use HEX", typ)
		}
	}
	for _, typ := range []string{"tinytext", "text", "longtext", "char", "json", "decimal", "datetime", "timestamp", "float", "double", "enum", "uuid"} {
		if !strings.HasPrefix(BuildVerifyColumnExpr(VerifyColumn{"c", typ}), "IFNULL(CAST(") {
			t.Errorf("%s must use CAST", typ)
		}
	}
}

func TestVerifyTableQuery(t *testing.T) {
	got := BuildVerifyTableQuery("turbo_db", VerifyTable{Name: "order items", Columns: []VerifyColumn{{"id", "int"}, {"raw", "blob"}}})
	want := "SELECT COUNT(*), COALESCE(BIT_XOR(CRC32(CONCAT_WS('#', " +
		"IFNULL(CAST(`id` AS CHAR CHARACTER SET utf8mb4), _utf8mb4 0x5C4E), " +
		"IFNULL(HEX(`raw`), _utf8mb4 0x5C4E)))), 0) FROM `turbo_db`.`order items`"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestVerifyScriptOrderAndParse(t *testing.T) {
	tables := []VerifyTable{
		{Name: "a", Columns: []VerifyColumn{{"id", "int"}}},
		{Name: "b", Columns: []VerifyColumn{{"id", "int"}, {"x", "blob"}}},
	}
	s := BuildVerifyScript("db1", tables)
	order := []string{"FLUSH TABLES WITH READ LOCK", "START TRANSACTION WITH CONSISTENT SNAPSHOT", "FLUSH BINARY LOGS",
		"SHOW MASTER STATUS", "UNLOCK TABLES", "SELECT 'T', COUNT(*)", "FROM `db1`.`a`", "FROM `db1`.`b`", "COMMIT"}
	pos := -1
	for _, k := range order {
		i := strings.Index(s[pos+1:], k)
		if i < 0 {
			t.Fatalf("%q missing or out of order in:\n%s", k, s)
		}
		pos += 1 + i
	}
	if !strings.Contains(s, "time_zone = '+00:00'") || strings.Count(s, "SELECT 'T'") != 2 {
		t.Fatalf("script:\n%s", s)
	}

	schema := []string{"C\ta\tid\tint", "C\tb\tid\tint", "C\tb\tx\tblob"}
	out := append([]string{"binlog.000412\t345\tturbo_db\t", "N\t2026-12-19 00:00:04", "T\t5\t77", "T\t0\t4294967295"}, schema...)
	r, err := ParseVerifyOutput(out, tables)
	if err != nil {
		t.Fatal(err)
	}
	if r.SnapshotFile != "binlog.000412" || r.TakenAt.Format("2006-01-02T15:04:05Z") != "2026-12-19T00:00:04Z" {
		t.Fatalf("%+v", r)
	}
	if r.Tables["a"] != (VerifyCount{5, 77}) || r.Tables["b"] != (VerifyCount{0, 4294967295}) {
		t.Fatalf("%+v", r.Tables)
	}
	d := r.data(8300 * 1e6)
	if d["duration_ms"].(int64) != 8300 || d["taken_at"] != "2026-12-19T00:00:04Z" {
		t.Fatalf("%+v", d)
	}

	// structure changed after the snapshot
	changed := append([]string{out[0], out[1], out[2], out[3]}, "C\ta\tid\tint", "C\tb\tid\tint", "C\tb\tx\tvarbinary")
	if _, err := ParseVerifyOutput(changed, tables); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("schema change must fail: %v", err)
	}
	for name, bad := range map[string][]string{
		"empty":     nil,
		"no binlog": {"", "N\t2026-12-19 00:00:04"},
		"no time":   {"binlog.000001\t4", "T\t1\t1", "T\t1\t1"},
		"count":     {"binlog.000001\t4", "N\t2026-12-19 00:00:04", "T\t1\t1"},
		"junk":      {"binlog.000001\t4", "N\t2026-12-19 00:00:04", "T\tx\t1", "T\t1\t1"},
	} {
		if _, err := ParseVerifyOutput(bad, tables); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestParseVerifySchema(t *testing.T) {
	got, err := ParseVerifySchema([]string{"C\tzeta\tid\tint", "C\tAlpha\tb\tblob", "C\tAlpha\ta\tint", "C\tAlpha\tc\tvarchar", "ignored line"})
	if err != nil {
		t.Fatal(err)
	}
	want := []VerifyTable{
		{"Alpha", []VerifyColumn{{"b", "blob"}, {"a", "int"}, {"c", "varchar"}}}, // order of appearance = ORDINAL_POSITION
		{"zeta", []VerifyColumn{{"id", "int"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	if _, err := ParseVerifySchema([]string{"C\tt\tco\\l\tint"}); err == nil {
		t.Error("backslash in a name must be refused")
	}
}

func TestValidateLocalAddr(t *testing.T) {
	for _, ok := range []string{"127.0.0.1:47200", "127.0.0.1:0", "localhost:47200", "[::1]:47200", "127.5.5.5:1"} {
		if err := validateLocalAddr(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"0.0.0.0:47200", ":47200", "192.168.1.5:47200", "example.com:80", "127.0.0.1", "127.0.0.1:x", "[::]:47200"} {
		if err := validateLocalAddr(bad); err == nil {
			t.Errorf("%s must be refused", bad)
		}
	}
}

func TestEnsureLocalKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "etc", "local.key")
	key, info, err := ensureLocalKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Created || len(key) != 64 || strings.Trim(key, "0123456789abcdef") != "" {
		t.Fatalf("key %q info %+v", key, info)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if g, err := user.LookupGroup("nobody"); err == nil {
		if info.Group != "nobody" || st.Mode().Perm() != 0o640 || fileGid(st) != g.Gid {
			t.Errorf("group nobody exists: info %+v mode %v gid %s", info, st.Mode().Perm(), fileGid(st))
		}
	} else if st.Mode().Perm() != 0o600 || info.Warning == "" {
		t.Errorf("fallback: mode %v warning %q", st.Mode().Perm(), info.Warning)
	}
	b, _ := os.ReadFile(path)
	if strings.TrimSpace(string(b)) != key {
		t.Error("file content differs from the returned key")
	}
	// existing key is kept
	k2, info2, err := ensureLocalKey(path)
	if err != nil || k2 != key || info2.Created {
		t.Fatalf("second call: %q %+v %v", k2, info2, err)
	}
	// world readable existing file is tightened
	os.Chmod(path, 0o644)
	ensureLocalKey(path)
	if st, _ := os.Stat(path); st.Mode().Perm()&0o007 != 0 {
		t.Errorf("mode %v still world readable", st.Mode().Perm())
	}
	// a too short / empty file is replaced
	os.WriteFile(path, []byte("\n"), 0o600)
	k3, info3, err := ensureLocalKey(path)
	if err != nil || !info3.Created || len(k3) != 64 || k3 == key {
		t.Fatalf("empty key file: %q %+v %v", k3, info3, err)
	}
}

func TestLocalAPIAuth(t *testing.T) {
	a := testAgent(t, "http://127.0.0.1:1")
	h := newLocalAPI(a, "s3cr3t-key-s3cr3t-key-s3cr3t-key-12").handler()
	do := func(method, path, auth string) int {
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	good := "Bearer s3cr3t-key-s3cr3t-key-s3cr3t-key-12"
	for name, c := range map[string]struct {
		method, path, auth string
		want               int
	}{
		"no header":      {"GET", "/local/v1/status", "", http.StatusUnauthorized},
		"wrong key":      {"GET", "/local/v1/status", "Bearer nope", http.StatusUnauthorized},
		"wrong scheme":   {"GET", "/local/v1/status", "Basic " + good[7:], http.StatusUnauthorized},
		"empty bearer":   {"GET", "/local/v1/status", "Bearer ", http.StatusUnauthorized},
		"post wrong key": {"POST", "/local/v1/backup/now", "Bearer nope", http.StatusUnauthorized},
		"unknown path":   {"GET", "/nope", "Bearer nope", http.StatusUnauthorized},
		"status ok":      {"GET", "/local/v1/status", good, http.StatusOK},
		"unknown action": {"POST", "/local/v1/backup/format", good, http.StatusNotFound},
		"wrong method":   {"GET", "/local/v1/backup/now", good, http.StatusMethodNotAllowed},
	} {
		if got := do(c.method, c.path, c.auth); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

func TestEnsureLocalKeyGroups(t *testing.T) {
	old := localKeyGroup
	defer func() { localKeyGroup = old }()

	localKeyGroup = "no-such-group-xyz"
	p1 := filepath.Join(t.TempDir(), "k")
	if _, info, err := ensureLocalKey(p1); err != nil || info.Warning == "" || info.Group != "" {
		t.Fatalf("missing group: %+v %v", info, err)
	}
	if st, _ := os.Stat(p1); st.Mode().Perm() != 0o600 {
		t.Errorf("missing group: mode %v, want 0600", st.Mode().Perm())
	}

	if os.Geteuid() != 0 {
		t.Skip("chown needs root")
	}
	g, err := user.LookupGroup("root")
	if err != nil {
		t.Skip("no group root")
	}
	localKeyGroup = "root"
	p2 := filepath.Join(t.TempDir(), "k")
	if _, info, err := ensureLocalKey(p2); err != nil || info.Group != "root" || info.Warning != "" {
		t.Fatalf("group root: %+v %v", info, err)
	}
	st, _ := os.Stat(p2)
	if st.Mode().Perm() != 0o640 || fileGid(st) != g.Gid {
		t.Errorf("mode %v gid %s", st.Mode().Perm(), fileGid(st))
	}
}
