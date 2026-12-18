package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// RotatingFile is an io.Writer that rotates at max bytes keeping `keep` old files
// (path.1 newest ... path.<keep> oldest).
type RotatingFile struct {
	mu   sync.Mutex
	path string
	max  int64
	keep int
	f    *os.File
	size int64
}

func OpenRotating(path string, max int64, keep int) (*RotatingFile, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	r := &RotatingFile{path: path, max: max, keep: keep}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *RotatingFile) open() error {
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	r.f, r.size = f, st.Size()
	return nil
}

func (r *RotatingFile) rotate() {
	if r.f != nil {
		r.f.Close()
		r.f = nil
	}
	os.Remove(r.path + "." + strconv.Itoa(r.keep))
	for i := r.keep - 1; i >= 1; i-- {
		os.Rename(r.path+"."+strconv.Itoa(i), r.path+"."+strconv.Itoa(i+1))
	}
	os.Rename(r.path, r.path+".1")
	_ = r.open()
}

func (r *RotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	if r.size > 0 && r.size+int64(len(p)) > r.max {
		r.rotate()
		if r.f == nil {
			return 0, os.ErrClosed
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

func (r *RotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f != nil {
		err := r.f.Close()
		r.f = nil
		return err
	}
	return nil
}

// Logger writes timestamped lines to one writer.
type Logger struct {
	mu sync.Mutex
	w  io.Writer
}

func NewLogger(w io.Writer) *Logger { return &Logger{w: w} }

func (l *Logger) logf(level, format string, args ...any) {
	if l == nil || l.w == nil {
		return
	}
	line := fmt.Sprintf("%s %-5s %s\n", time.Now().UTC().Format("2006-01-02T15:04:05Z"), level, fmt.Sprintf(format, args...))
	l.mu.Lock()
	io.WriteString(l.w, line)
	l.mu.Unlock()
}

func (l *Logger) Infof(f string, a ...any)  { l.logf("INFO", f, a...) }
func (l *Logger) Warnf(f string, a ...any)  { l.logf("WARN", f, a...) }
func (l *Logger) Errorf(f string, a ...any) { l.logf("ERROR", f, a...) }

// setupLogger logs to the file (rotating at 10 MB, keeping 3) and, unless
// TURBO_AGENT_STDERR=0, to stderr. If the file cannot be opened it falls back to stderr.
func setupLogger(p Paths) *Logger {
	var ws []io.Writer
	var fileErr error
	if p.Log != "" {
		rf, err := OpenRotating(p.Log, 10*1024*1024, 3)
		if err != nil {
			fileErr = err
		} else {
			ws = append(ws, rf)
		}
	}
	if os.Getenv("TURBO_AGENT_STDERR") != "0" || len(ws) == 0 {
		ws = append(ws, os.Stderr)
	}
	l := NewLogger(io.MultiWriter(ws...))
	if fileErr != nil {
		l.Warnf("cannot open log file %s: %v (logging to stderr only)", p.Log, fileErr)
	}
	return l
}
