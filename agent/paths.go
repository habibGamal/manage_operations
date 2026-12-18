package main

import (
	"flag"
	"os"
	"path/filepath"
)

const (
	defaultConfig = "/etc/turbo-agent/config.json"
	defaultState  = "/var/lib/turbo-agent"
	defaultPos    = "/var/www/turbo_restaurant"
	defaultLog    = "/var/log/turbo-agent.log"
	defaultBinary = "/usr/local/bin/turbo-agent"
)

// Paths holds every filesystem location the agent uses, so tests and local
// runs can redirect them.
type Paths struct {
	Config   string
	StateDir string
	PosDir   string
	Log      string
	Binary   string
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
	return p
}

func (p Paths) LaravelDir() string { return filepath.Join(p.PosDir, "larament") }
func (p Paths) EnvFile() string    { return filepath.Join(p.LaravelDir(), ".env") }
func (p Paths) OutboxDir() string  { return filepath.Join(p.StateDir, "outbox") }
func (p Paths) SeenFile() string   { return filepath.Join(p.StateDir, "seen.json") }
func (p Paths) StatusFile() string { return filepath.Join(p.StateDir, "status.json") }
