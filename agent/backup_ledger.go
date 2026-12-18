package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Backup limits (protocol 7.1, 7.7).
const (
	defaultIntervalMinutes = 30
	minIntervalMinutes     = 5
	maxIntervalMinutes     = 240
	purgeAfter             = 7 * 24 * time.Hour
	warnUnconfirmedAfter   = 10 * 24 * time.Hour
	maxLedgerPieces        = 3000
	maxPastConfirmed       = 2000

	defaultFullEveryDays = 7 // protocol 8.1
	defaultFullHour      = 3 // local hour of the day
	maxFullEveryDays     = 365
	maxFulls             = 10 // completed copies kept in the ledger (8.4)
)

// clampInterval applies the 5..240 minute range; 0 or less means "default".
func clampInterval(n int) int {
	switch {
	case n <= 0:
		return defaultIntervalMinutes
	case n < minIntervalMinutes:
		return minIntervalMinutes
	case n > maxIntervalMinutes:
		return maxIntervalMinutes
	}
	return n
}

// chainNext is chain_seq = hex(sha256(chain_{seq-1} + sha256_seq)); both are
// hex strings concatenated as text and chain_0 is "". Identical to PHP
// hash('sha256', $prev.$sha).
func chainNext(prev, sha string) string {
	h := sha256.Sum256([]byte(prev + sha))
	return hex.EncodeToString(h[:])
}

// Piece is one binlog file in the epoch's ledger. Pieces are numbered 1..n
// without gaps; Confirmed means the server's receipt matched the agent's chain.
type Piece struct {
	Seq         int    `json:"seq"`
	File        string `json:"file"`
	GtidFrom    string `json:"gtid_from"`
	GtidTo      string `json:"gtid_to"`
	FileTime    string `json:"file_time,omitempty"` // mtime of the closed binlog file
	RawSize     int64  `json:"raw_size,omitempty"`
	Sha256      string `json:"sha256,omitempty"`
	Chain       string `json:"chain,omitempty"`
	Confirmed   bool   `json:"confirmed"`
	ConfirmedAt string `json:"confirmed_at,omitempty"`
}

// Ledger is the whole backup state, persisted atomically in
// <state-dir>/backup-ledger.json. It deliberately lives in the state dir and
// not in config.json, because a re-enrollment rewrites the config.
type Ledger struct {
	Version          int      `json:"version"`
	Enabled          bool     `json:"enabled"`
	IntervalMinutes  int      `json:"interval_minutes"`
	Epoch            string   `json:"epoch"`
	EpochFirstFile   string   `json:"epoch_first_file"`
	Halted           string   `json:"halted,omitempty"` // "chain_mismatch"
	HaltedReason     string   `json:"halted_reason,omitempty"`
	Chain            string   `json:"chain"`
	LastConfirmedSeq int      `json:"last_confirmed_seq"`
	LastConfirmedAt  string   `json:"last_confirmed_at"`
	LastGtidTo       string   `json:"last_gtid_to"`
	LastCycleAt      string   `json:"last_cycle_at,omitempty"`
	Pieces           []Piece  `json:"pieces"`
	PastConfirmed    []string `json:"past_confirmed_files,omitempty"` // confirmed files of earlier epochs

	// Full copies (protocol section 8).
	FullEveryDays   int            `json:"full_every_days"`
	FullHour        int            `json:"full_hour"`
	FullsInProgress []FullTransfer `json:"fulls_in_progress,omitempty"`
	Fulls           []FullDone     `json:"fulls,omitempty"`         // last 10 confirmed copies, oldest first
	FilesPending    bool           `json:"files_pending,omitempty"` // a full job started and its files copy is not confirmed yet
	// HoldEpoch is the epoch started by a restore: nothing is uploaded until
	// the server stored the command's finished event (8.8).
	HoldEpoch string `json:"hold_epoch,omitempty"`
}

const haltChainMismatch = "chain_mismatch"

func loadLedger(path string) (*Ledger, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return newLedger(), nil
	}
	if err != nil {
		return nil, err
	}
	var l Ledger
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, err
	}
	l.Version = 1
	if l.IntervalMinutes <= 0 {
		l.IntervalMinutes = defaultIntervalMinutes
	}
	if l.FullEveryDays <= 0 { // ledger of agent 0.2.0 or older
		l.FullEveryDays, l.FullHour = defaultFullEveryDays, defaultFullHour
	}
	return &l, nil
}

func newLedger() *Ledger {
	return &Ledger{Version: 1, IntervalMinutes: defaultIntervalMinutes, FullEveryDays: defaultFullEveryDays, FullHour: defaultFullHour}
}

// clampFullEvery / clampFullHour apply the ranges 1..365 days and 0..23 (local hour).
func clampFullEvery(n int) int {
	switch {
	case n < 1:
		return defaultFullEveryDays
	case n > maxFullEveryDays:
		return maxFullEveryDays
	}
	return n
}

func clampFullHour(n int) int {
	switch {
	case n < 0:
		return defaultFullHour
	case n > 23:
		return 23
	}
	return n
}

func saveLedger(path string, l *Ledger) error {
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(b, '\n'), 0o600)
}

func (l *Ledger) clone() *Ledger {
	c := *l
	c.Pieces = append([]Piece(nil), l.Pieces...)
	c.PastConfirmed = append([]string(nil), l.PastConfirmed...)
	c.FullsInProgress = append([]FullTransfer(nil), l.FullsInProgress...)
	c.Fulls = append([]FullDone(nil), l.Fulls...)
	return &c
}

// startEpoch begins a new epoch: confirmed files of the old one are
// remembered for purging, the ledger of pieces starts empty and a halt is lifted.
func (l *Ledger) startEpoch(id string, interval int) {
	for _, p := range l.Pieces {
		if p.Confirmed {
			l.PastConfirmed = append(l.PastConfirmed, p.File)
		}
	}
	if len(l.PastConfirmed) > maxPastConfirmed {
		l.PastConfirmed = l.PastConfirmed[len(l.PastConfirmed)-maxPastConfirmed:]
	}
	l.Enabled = true
	l.IntervalMinutes = clampInterval(interval)
	l.Epoch = id
	l.EpochFirstFile = ""
	l.Halted, l.HaltedReason = "", ""
	l.Chain, l.LastConfirmedSeq, l.LastConfirmedAt, l.LastGtidTo = "", 0, "", ""
	l.LastCycleAt = ""
	l.Pieces = nil
	l.FilesPending = false
	l.HoldEpoch = ""
}

func (l *Ledger) piece(seq int) *Piece {
	for i := range l.Pieces {
		if l.Pieces[i].Seq == seq {
			return &l.Pieces[i]
		}
	}
	return nil
}

func (l *Ledger) lastSeq() int {
	if n := len(l.Pieces); n > 0 {
		return l.Pieces[n-1].Seq
	}
	return 0
}

// waiting returns the unconfirmed pieces, lowest seq first.
func (l *Ledger) waiting() []Piece {
	var out []Piece
	for _, p := range l.Pieces {
		if !p.Confirmed {
			out = append(out, p)
		}
	}
	return out
}

func (l *Ledger) hasFile(name string) bool {
	for _, p := range l.Pieces {
		if p.File == name {
			return true
		}
	}
	return false
}

// confirmedFiles is the set of binlog files known to be safe on the server.
func (l *Ledger) confirmedFiles() map[string]bool {
	m := make(map[string]bool, len(l.Pieces)+len(l.PastConfirmed))
	for _, f := range l.PastConfirmed {
		m[f] = true
	}
	for _, p := range l.Pieces {
		if p.Confirmed {
			m[p.File] = true
		}
	}
	return m
}

// trim keeps the ledger bounded: the oldest confirmed pieces go first.
func (l *Ledger) trim() {
	if len(l.Pieces) <= maxLedgerPieces {
		return
	}
	cut := 0
	for cut < len(l.Pieces)-maxLedgerPieces/2 && l.Pieces[cut].Confirmed {
		cut++
	}
	for _, p := range l.Pieces[:cut] {
		l.PastConfirmed = append(l.PastConfirmed, p.File)
	}
	l.Pieces = append([]Piece(nil), l.Pieces[cut:]...)
	if len(l.PastConfirmed) > maxPastConfirmed {
		l.PastConfirmed = l.PastConfirmed[len(l.PastConfirmed)-maxPastConfirmed:]
	}
}

// ---- binlog file helpers ----

// binlogFile is one row of SHOW BINARY LOGS plus the file's mtime.
type binlogFile struct {
	Name  string
	Size  int64
	MTime time.Time
}

// binlogNum extracts the numeric suffix of "binlog.000318".
func binlogNum(name string) (int, bool) {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return 0, false
	}
	n, err := strconv.Atoi(name[i+1:])
	return n, err == nil
}

// selectPurge picks the file for `PURGE BINARY LOGS TO '<file>'` (7.7): every
// file before it must be confirmed and older than 7 days, and the last file
// (the open one) is never purged. It returns "" when nothing can go. Files
// are in SHOW BINARY LOGS order; one unconfirmed or young file stops the run
// because PURGE removes everything before the target.
func selectPurge(files []binlogFile, confirmed map[string]bool, now time.Time) string {
	k := -1
	for i := 0; i < len(files)-1; i++ {
		f := files[i]
		if !confirmed[f.Name] || f.MTime.IsZero() || now.Sub(f.MTime) <= purgeAfter {
			break
		}
		k = i
	}
	if k < 0 {
		return ""
	}
	return files[k+1].Name
}

// unconfirmedOld counts closed files of the current epoch that are not
// confirmed and older than 10 days (7.7 warning). Files from before the epoch
// are never backed up and are left out.
func unconfirmedOld(files []binlogFile, l *Ledger, now time.Time) int {
	first, ok := binlogNum(l.EpochFirstFile)
	if !l.Enabled || !ok {
		return 0
	}
	conf := l.confirmedFiles()
	n := 0
	for i := 0; i < len(files)-1; i++ {
		f := files[i]
		num, ok := binlogNum(f.Name)
		if ok && num >= first && !conf[f.Name] && !f.MTime.IsZero() && now.Sub(f.MTime) > warnUnconfirmedAfter {
			n++
		}
	}
	return n
}

func sortBinlogs(files []binlogFile) {
	sort.SliceStable(files, func(i, j int) bool {
		a, aok := binlogNum(files[i].Name)
		b, bok := binlogNum(files[j].Name)
		if aok && bok {
			return a < b
		}
		return files[i].Name < files[j].Name
	})
}
