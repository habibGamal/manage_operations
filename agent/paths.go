package main

import (
	"flag"
	"os"
	"path/filepath"
)

const (
	defaultConfig    = "/etc/turbo-agent/config.json"
	defaultState     = "/var/lib/turbo-agent"
	defaultPos       = "/var/www/turbo_restaurant"
	defaultLog       = "/var/log/turbo-agent.log"
	defaultBinary    = "/usr/local/bin/turbo-agent"
	defaultMyCnf     = "/etc/my.cnf.d"
	defaultMariaDB   = "mariadb"
	defaultDump      = "mariadb-dump"
	defaultDBRestart = "rc-service mariadb restart"
)

// Paths holds every filesystem location the agent uses, so tests and local
// runs can redirect them.
type Paths struct {
	Config   string
	StateDir string
	PosDir   string
	Log      string
	Binary   string

	// MariaDB / backup (protocol section 7).
	MyCnfDir    string // where turbo-backup.cnf is written
	MariaDB     string // mariadb client binary
	MariaDBDump string // mariadb-dump binary (protocol 8.3)
	BinlogDir   string // directory with the binlog files; empty = from @@log_bin_basename
	DBRestart   string // shell command that restarts MariaDB

	// Local API for the POS (protocol 9.2); empty LocalAddr disables it.
	LocalAddr string // loopback listen address
	LocalKey  string // key file
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// addPathFlags registers the path flags (default: env var, then built-in).
func addPathFlags(fs *flag.FlagSet) *Paths {
	p := &Paths{}
	fs.StringVar(&p.Config, "config", envOr("TURBO_AGENT_CONFIG", defaultConfig), "config file (env TURBO_AGENT_CONFIG)")
	fs.StringVar(&p.StateDir, "state-dir", envOr("TURBO_AGENT_STATE_DIR", defaultState), "state directory (env TURBO_AGENT_STATE_DIR)")
	fs.StringVar(&p.PosDir, "pos-dir", envOr("TURBO_AGENT_POS_DIR", defaultPos), "POS repository (env TURBO_AGENT_POS_DIR)")
	fs.StringVar(&p.Log, "log", envOr("TURBO_AGENT_LOG", defaultLog), "log file (env TURBO_AGENT_LOG)")
	fs.StringVar(&p.Binary, "binary", envOr("TURBO_AGENT_BIN", defaultBinary), "installed binary watched for self-restart (env TURBO_AGENT_BIN)")
	fs.StringVar(&p.MyCnfDir, "mycnf-dir", envOr("TURBO_AGENT_MYCNF_DIR", defaultMyCnf), "MariaDB include dir for turbo-backup.cnf (env TURBO_AGENT_MYCNF_DIR)")
	fs.StringVar(&p.MariaDB, "mariadb-bin", envOr("TURBO_AGENT_MARIADB", defaultMariaDB), "mariadb client binary (env TURBO_AGENT_MARIADB)")
	fs.StringVar(&p.MariaDBDump, "mariadb-dump-bin", envOr("TURBO_AGENT_MARIADB_DUMP", defaultDump), "mariadb-dump binary (env TURBO_AGENT_MARIADB_DUMP)")
	fs.StringVar(&p.BinlogDir, "binlog-dir", envOr("TURBO_AGENT_BINLOG_DIR", ""), "binlog directory; default from @@log_bin_basename (env TURBO_AGENT_BINLOG_DIR)")
	fs.StringVar(&p.DBRestart, "db-restart-cmd", envOr("TURBO_AGENT_DB_RESTART", defaultDBRestart), "shell command that restarts MariaDB (env TURBO_AGENT_DB_RESTART)")
	fs.StringVar(&p.LocalAddr, "local-addr", envOr("TURBO_AGENT_LOCAL_ADDR", defaultLocalAddr), "local API listen address, loopback only (env TURBO_AGENT_LOCAL_ADDR)")
	fs.StringVar(&p.LocalKey, "local-key", envOr("TURBO_AGENT_LOCAL_KEY", defaultLocalKey), "local API key file (env TURBO_AGENT_LOCAL_KEY)")
	return p
}

func (p Paths) LaravelDir() string   { return filepath.Join(p.PosDir, "larament") }
func (p Paths) EnvFile() string      { return filepath.Join(p.LaravelDir(), ".env") }
func (p Paths) OutboxDir() string    { return filepath.Join(p.StateDir, "outbox") }
func (p Paths) SeenFile() string     { return filepath.Join(p.StateDir, "seen.json") }
func (p Paths) StatusFile() string   { return filepath.Join(p.StateDir, "status.json") }
func (p Paths) LedgerFile() string   { return filepath.Join(p.StateDir, "backup-ledger.json") }
func (p Paths) BackupTmpDir() string { return filepath.Join(p.StateDir, "backup-tmp") }

// FullTmpDir holds full copies in the making and restore downloads (8.3).
func (p Paths) FullTmpDir() string { return filepath.Join(p.StateDir, "tmp") }

// RestoreSafetyDir keeps the last safety dumps of backup.restore (8.8).
func (p Paths) RestoreSafetyDir() string { return filepath.Join(p.StateDir, "restore-safety") }

func (p Paths) dumpBin() string {
	if p.MariaDBDump != "" {
		return p.MariaDBDump
	}
	return defaultDump
}
