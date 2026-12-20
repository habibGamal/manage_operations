package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// version is injected with -ldflags "-X main.version=...".
var version = "dev"

func main() { os.Exit(realMain(os.Args[1:], os.Stdout, os.Stderr)) }

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: turbo-agent <run|enroll|status|version> [flags]")
	fmt.Fprintln(w, "flags: --config --state-dir --pos-dir --log --binary (env TURBO_AGENT_CONFIG, _STATE_DIR, _POS_DIR, _LOG, _BIN)")
	fmt.Fprintln(w, "       --mycnf-dir --mariadb-bin --mariadb-dump-bin --binlog-dir --db-restart-cmd\n       (env TURBO_AGENT_MYCNF_DIR, _MARIADB, _MARIADB_DUMP, _BINLOG_DIR, _DB_RESTART)")
	fmt.Fprintln(w, "       --local-addr --local-key (env TURBO_AGENT_LOCAL_ADDR, _LOCAL_KEY); local API on 127.0.0.1:47200 for the POS")
}

func realMain(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, version)
		return 0
	case "run", "enroll", "status":
	case "help", "--help", "-h":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n", cmd)
		usage(stderr)
		return 2
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	p := addPathFlags(fs)
	if err := fs.Parse(rest); err != nil {
		return 2
	}
	if cmd == "run" && p.LocalAddr != "" {
		if err := validateLocalAddr(p.LocalAddr); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	switch cmd {
	case "status":
		return cmdStatus(*p, stdout)
	case "enroll":
		log := NewLogger(stderr)
		a := NewAgent(*p, log, version)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		c, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		if err := a.enroll(c); err != nil {
			fmt.Fprintf(stderr, "enrollment failed: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "enrolled as %s (%s); config written to %s\n", a.cfg.AppID, a.cfg.AppName, p.Config)
		return 0
	default: // run
		log := setupLogger(*p)
		a := NewAgent(*p, log, version)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := a.Run(ctx); err != nil {
			log.Errorf("fatal: %v", err)
			return 1
		}
		return 0
	}
}

func cmdStatus(p Paths, w io.Writer) int {
	fmt.Fprintf(w, "turbo-agent %s\n", version)
	fmt.Fprintf(w, "config: %s\nstate:  %s\npos:    %s\nlog:    %s\n", p.Config, p.StateDir, p.PosDir, p.Log)
	c, err := loadConfig(p.Config)
	if err != nil {
		fmt.Fprintf(w, "enrolled: no (%v)\n", err)
	} else {
		fmt.Fprintf(w, "enrolled: %v\napp_id: %s\napp_name: %s\nserver: %s\nenrolled_at: %s\n",
			c.AgentKey != "", c.AppID, c.AppName, c.OpsURL, c.EnrolledAt)
		fmt.Fprintf(w, "heartbeat: %ds idle / %ds busy, poll: %ds\n", c.HeartbeatSeconds, c.BusyHeartbeatSeconds, c.PollSeconds)
	}
	if b, err := os.ReadFile(p.StatusFile()); err == nil {
		var s Status
		if json.Unmarshal(b, &s) == nil {
			fmt.Fprintf(w, "last heartbeat: %s (ok=%v)\n", s.LastHeartbeatAt, s.LastHeartbeatOK)
			if s.LastError != "" {
				fmt.Fprintf(w, "last error: %s\n", s.LastError)
			}
			if lc := s.LastCommand; lc != nil {
				fmt.Fprintf(w, "last command: %s %s -> %s at %s %s\n", lc.Type, lc.ID, lc.Status, lc.FinishedAt, lc.Message)
			}
		}
	} else {
		fmt.Fprintln(w, "no status recorded yet (agent has not run)")
	}
	if l, err := loadLedger(p.LedgerFile()); err == nil && (l.Enabled || l.Epoch != "") {
		fmt.Fprintf(w, "backup: enabled=%v every %d min, epoch %s, first file %s\n", l.Enabled, l.IntervalMinutes, l.Epoch, l.EpochFirstFile)
		fmt.Fprintf(w, "backup: last confirmed seq %d at %s, %d piece(s) waiting\n", l.LastConfirmedSeq, l.LastConfirmedAt, len(l.waiting()))
		if l.Halted != "" {
			fmt.Fprintf(w, "backup: STOPPED (%s) %s\n", l.Halted, l.HaltedReason)
		}
	}
	if ids := leftoverOutboxes(p.OutboxDir()); len(ids) > 0 {
		fmt.Fprintf(w, "unsent outbox files: %d\n", len(ids))
	}
	return 0
}
