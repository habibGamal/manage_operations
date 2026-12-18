package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	maxLineBytes = 4000
	maxRawLine   = 16 * 1024
)

// CmdSpec describes one process to run.
type CmdSpec struct {
	Dir    string
	Env    []string // extra KEY=VALUE entries
	AsUser string   // run as this user via su; empty = current user
	Name   string
	Args   []string
	Stdin  io.Reader // optional: fed to the process
	Stdout io.Writer // optional: receives raw stdout (no line splitting, no log events)
}

// Runner runs a process, streaming each output line to onLine. It returns the
// exit code; err is non-nil only when the process could not be run to
// completion (start failure, context cancelled or timed out).
type Runner interface {
	Run(ctx context.Context, spec CmdSpec, onLine func(stream, line string)) (int, error)
}

// ExecRunner is the real Runner.
type ExecRunner struct{}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (ExecRunner) Run(ctx context.Context, spec CmdSpec, onLine func(stream, line string)) (int, error) {
	name, args, dir := spec.Name, spec.Args, spec.Dir
	if spec.AsUser != "" {
		parts := []string{"exec", shQuote(spec.Name)}
		for _, a := range spec.Args {
			parts = append(parts, shQuote(a))
		}
		inner := strings.Join(parts, " ")
		if spec.Dir != "" {
			inner = "cd " + shQuote(spec.Dir) + " && " + inner
		}
		name, args, dir = "su", []string{"-s", "/bin/sh", spec.AsUser, "-c", inner}, ""
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), spec.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // whole process group
	}
	cmd.WaitDelay = 3 * time.Second
	so := &lineWriter{stream: "stdout", emit: onLine}
	se := &lineWriter{stream: "stderr", emit: onLine}
	cmd.Stdout, cmd.Stderr = so, se
	if spec.Stdout != nil {
		cmd.Stdout = spec.Stdout
	}
	if spec.Stdin != nil {
		cmd.Stdin = spec.Stdin
	}
	err := cmd.Run()
	so.Flush()
	se.Flush()
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	return -1, err
}

// lineWriter splits a byte stream into lines (\n, \r\n or bare \r), replaces
// invalid UTF-8 and cuts lines at maxLineBytes.
type lineWriter struct {
	stream string
	emit   func(stream, line string)
	buf    []byte
	prevCR bool
}

func (w *lineWriter) Write(p []byte) (int, error) {
	for _, b := range p {
		switch b {
		case '\n':
			if w.prevCR && len(w.buf) == 0 {
				w.prevCR = false
				continue
			}
			w.emitLine()
			w.prevCR = false
		case '\r':
			if len(w.buf) > 0 {
				w.emitLine()
			}
			w.prevCR = true
		default:
			w.prevCR = false
			if len(w.buf) < maxRawLine {
				w.buf = append(w.buf, b)
			}
		}
	}
	return len(p), nil
}

func (w *lineWriter) Flush() {
	if len(w.buf) > 0 {
		w.emitLine()
	}
}

func (w *lineWriter) emitLine() {
	line := sanitizeLine(w.buf)
	w.buf = w.buf[:0]
	if w.emit != nil {
		w.emit(w.stream, line)
	}
}

// sanitizeLine makes b valid UTF-8 and at most maxLineBytes long.
func sanitizeLine(b []byte) string {
	s := strings.ToValidUTF8(string(bytes.TrimRight(b, "\x00")), "\uFFFD")
	if len(s) > maxLineBytes {
		n := maxLineBytes
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n]
	}
	return s
}

// parseMarker recognises "::step:: <key> <label words>".
func parseMarker(line string) (key, label string, ok bool) {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "::step::") {
		return "", "", false
	}
	f := strings.Fields(strings.TrimPrefix(t, "::step::"))
	if len(f) == 0 {
		return "", "", false
	}
	key = f[0]
	label = strings.Join(f[1:], " ")
	if label == "" {
		label = key
	}
	return key, label, true
}
