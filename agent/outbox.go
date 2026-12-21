package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Event is one command event (contract section 3).
type Event struct {
	Seq  int            `json:"seq"`
	Type string         `json:"type"`
	At   string         `json:"at"`
	Data map[string]any `json:"data"`
}

// Outbox is the durable, per-command event queue. Every event is appended to
// <dir>/<command-id>.jsonl before it is sent; the file is removed once the
// server acknowledged the finished event. Sequence numbers never change, so
// resending a batch is safe.
type Outbox struct {
	mu          sync.Mutex
	ID          string
	path        string
	f           *os.File
	events      []Event // not yet acknowledged
	seq         int
	finishedSeq int
	done        bool
	kick        chan struct{}
}

// OpenOutbox opens (and loads, if it exists) the outbox of a command.
func OpenOutbox(dir, id string) (*Outbox, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	o := &Outbox{ID: id, path: filepath.Join(dir, id+".jsonl"), kick: make(chan struct{}, 1)}
	if f, err := os.Open(o.path); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			var e Event
			if json.Unmarshal(sc.Bytes(), &e) != nil || e.Seq <= 0 {
				continue
			}
			o.events = append(o.events, e)
			if e.Seq > o.seq {
				o.seq = e.Seq
			}
			if e.Type == "finished" {
				o.finishedSeq = e.Seq
			}
		}
		f.Close()
	}
	return o, nil
}

// Add appends an event, assigning the next seq, persisting it first.
func (o *Outbox) Add(typ string, data map[string]any) Event {
	if data == nil {
		data = map[string]any{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.seq++
	e := Event{Seq: o.seq, Type: typ, At: time.Now().UTC().Format(time.RFC3339), Data: data}
	if typ == "finished" {
		o.finishedSeq = e.Seq
	}
	o.events = append(o.events, e)
	if o.f == nil {
		o.f, _ = os.OpenFile(o.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	}
	if o.f != nil {
		if b, err := json.Marshal(e); err == nil {
			o.f.Write(append(b, '\n'))
		}
	}
	return e
}

func (o *Outbox) Kick() {
	select {
	case o.kick <- struct{}{}:
	default:
	}
}

// Pending returns up to max unacknowledged events, oldest first.
func (o *Outbox) Pending(max int) []Event {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(o.events)
	if max > 0 && n > max {
		n = max
	}
	return append([]Event(nil), o.events[:n]...)
}

func (o *Outbox) HasFinished() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.finishedSeq > 0
}

// Ack records that the server stored everything up to lastSeq.
func (o *Outbox) Ack(lastSeq int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	i := 0
	for i < len(o.events) && o.events[i].Seq <= lastSeq {
		i++
	}
	o.events = o.events[i:]
	if o.finishedSeq > 0 && lastSeq >= o.finishedSeq {
		o.finishLocked()
	}
}

// Abandon drops the outbox (server says the command does not exist).
func (o *Outbox) Abandon() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = nil
	o.finishLocked()
}

func (o *Outbox) finishLocked() {
	o.done = true
	if o.f != nil {
		o.f.Close()
		o.f = nil
	}
	os.Remove(o.path)
}

func (o *Outbox) Done() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.done
}

// Close releases the file handle without deleting it.
func (o *Outbox) Close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.f != nil {
		o.f.Close()
		o.f = nil
	}
}

// leftoverOutboxes lists command ids with outbox files in dir.
func leftoverOutboxes(dir string) []string {
	ents, _ := os.ReadDir(dir)
	var ids []string
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() && filepath.Ext(n) == ".jsonl" {
			ids = append(ids, n[:len(n)-len(".jsonl")])
		}
	}
	return ids
}

// Emitter writes typed events to an outbox for one running command.
type Emitter struct {
	ob    *Outbox
	start time.Time
}

func NewEmitter(ob *Outbox) *Emitter { return &Emitter{ob: ob, start: time.Now()} }

func (e *Emitter) Accepted() {
	e.ob.Add("accepted", nil)
	e.ob.Kick()
}

func (e *Emitter) Step(key, label, status string) {
	e.ob.Add("step", map[string]any{"key": key, "label": label, "status": status})
}

func (e *Emitter) Log(stream, line string) {
	e.ob.Add("log", map[string]any{"stream": stream, "line": line})
}

// Finish is the payload of the finished event.
type Finish struct {
	Status   string
	ExitCode int
	Message  string
	Before   *string
	After    *string
	Deploy   bool
	Verify   map[string]any // backup.verify result (9.1), sent as finished.data.verify
}

func (e *Emitter) Finish(f Finish) {
	d := map[string]any{
		"status":      f.Status,
		"exit_code":   f.ExitCode,
		"duration_ms": time.Since(e.start).Milliseconds(),
		"message":     f.Message,
	}
	if f.Deploy {
		d["pos_version_before"] = f.Before
		d["pos_version_after"] = f.After
	}
	if f.Verify != nil {
		d["verify"] = f.Verify
	}
	e.ob.Add("finished", d)
	e.ob.Kick()
}
