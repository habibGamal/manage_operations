package main

// Fake manage_operations endpoints for full copies (protocol 8.4) and the
// restore download (8.8).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type srvFull struct {
	id, epoch, kind, sha string
	size, chunkSize      int64
	chunks               int
	rawSize              int64
	binlogFile, gtid     string
	binlogPos            int64
	madeAt               string
	parts                map[int][]byte
	status               string // uploading | complete | failed
	joined               []byte
}

type fullPut struct {
	id string
	n  int
}

type fakeFulls struct {
	bk *fakeBackup

	mu      sync.Mutex
	items   []*srvFull
	posts   int
	puts    []fullPut
	gets    int
	runs    int // completes answered
	dlRange []string

	// fault injection (each fires once)
	dropChunk      int    // abort the connection at this chunk number (0 = off; chunk 0 cannot be dropped)
	postErr        int    // answer the next POST /backup/fulls with this status ...
	postErrCode    string // ... and this error code
	chunkErr       int    // answer the next chunk PUT with this status ...
	chunkErrCode   string // ... and this code
	badCompleteSha bool   // the next complete answers 422 sha_mismatch and fails the copy
	chunkDelay     time.Duration

	// restore download
	restores   map[string][]byte
	cutAt      int // first download sends only this many bytes, then the connection dies
	dlStatus   int // when set, answer the download with it
	dlStatusCt int
}

func newFakeFulls(bk *fakeBackup) *fakeFulls {
	return &fakeFulls{bk: bk, restores: map[string][]byte{}}
}

func (s *fakeFulls) set(fn func(s *fakeFulls)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
}

func (s *fakeFulls) all() []*srvFull {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*srvFull(nil), s.items...)
}

func (s *fakeFulls) completed(kind string) []*srvFull {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*srvFull
	for _, f := range s.items {
		if f.kind == kind && f.status == "complete" {
			out = append(out, f)
		}
	}
	return out
}

func (s *fakeFulls) find(id string) *srvFull {
	for _, f := range s.items {
		if f.id == id {
			return f
		}
	}
	return nil
}

func (f *srvFull) received() []int {
	out := []int{}
	for n := 0; n < f.chunks; n++ {
		if _, ok := f.parts[n]; ok {
			out = append(out, n)
		}
	}
	return out
}

func jsonOut(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (s *fakeFulls) post(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Epoch      string `json:"epoch"`
		Kind       string `json:"kind"`
		Size       int64  `json:"size"`
		Sha256     string `json:"sha256"`
		ChunkSize  int64  `json:"chunk_size"`
		Chunks     int    `json:"chunks"`
		RawSize    int64  `json:"raw_size"`
		BinlogFile string `json:"binlog_file"`
		BinlogPos  int64  `json:"binlog_pos"`
		GtidPos    string `json:"gtid_pos"`
		MadeAt     string `json:"made_at"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jsonOut(w, 422, map[string]string{"error": "bad_json"})
		return
	}
	s.bk.mu.Lock()
	epoch := s.bk.epoch
	s.bk.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.posts++
	if s.postErr != 0 {
		st, code := s.postErr, s.postErrCode
		s.postErr = 0
		jsonOut(w, st, map[string]string{"error": code})
		return
	}
	if b.Epoch != epoch {
		jsonOut(w, 409, map[string]string{"error": "wrong_epoch"})
		return
	}
	if b.Kind != "db" && b.Kind != "files" || b.Size <= 0 || len(b.Sha256) != 64 || b.ChunkSize <= 0 ||
		int64(b.Chunks) != (b.Size+b.ChunkSize-1)/b.ChunkSize {
		jsonOut(w, 422, map[string]string{"error": "validation"})
		return
	}
	if _, err := time.Parse(time.RFC3339, b.MadeAt); err != nil {
		jsonOut(w, 422, map[string]string{"error": "validation_made_at"})
		return
	}
	for _, f := range s.items {
		if f.epoch == b.Epoch && f.kind == b.Kind && f.sha == b.Sha256 && f.status != "failed" {
			jsonOut(w, 200, map[string]any{"id": f.id, "status": f.status, "received_chunks": f.received()})
			return
		}
	}
	f := &srvFull{id: fmt.Sprintf("full-%d", len(s.items)+1), epoch: b.Epoch, kind: b.Kind, sha: b.Sha256, size: b.Size,
		chunkSize: b.ChunkSize, chunks: b.Chunks, rawSize: b.RawSize, binlogFile: b.BinlogFile, binlogPos: b.BinlogPos,
		gtid: b.GtidPos, madeAt: b.MadeAt, parts: map[int][]byte{}, status: "uploading"}
	s.items = append(s.items, f)
	jsonOut(w, 201, map[string]any{"id": f.id, "status": f.status, "received_chunks": []int{}})
}

func (s *fakeFulls) get(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gets++
	f := s.find(r.PathValue("id"))
	if f == nil {
		jsonOut(w, 404, map[string]string{"error": "not_found"})
		return
	}
	jsonOut(w, 200, map[string]any{"id": f.id, "kind": f.kind, "status": f.status, "received_chunks": f.received()})
}

func (s *fakeFulls) chunk(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.PathValue("n"))
	body := make([]byte, 0, 1024)
	buf := make([]byte, 32*1024)
	for {
		k, err := r.Body.Read(buf)
		body = append(body, buf[:k]...)
		if err != nil {
			break
		}
	}
	s.mu.Lock()
	delay := s.chunkDelay
	s.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.find(r.PathValue("id"))
	if f == nil {
		jsonOut(w, 404, map[string]string{"error": "not_found"})
		return
	}
	s.puts = append(s.puts, fullPut{f.id, n})
	if s.dropChunk != 0 && n == s.dropChunk {
		s.dropChunk = 0
		panic(http.ErrAbortHandler)
	}
	if s.chunkErr != 0 {
		st, code := s.chunkErr, s.chunkErrCode
		s.chunkErr = 0
		jsonOut(w, st, map[string]string{"error": code})
		return
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != r.Header.Get("X-Chunk-Sha256") {
		jsonOut(w, 422, map[string]string{"error": "sha_mismatch"})
		return
	}
	want := f.chunkSize
	if n == f.chunks-1 {
		want = f.size - int64(n)*f.chunkSize
	}
	if n < 0 || n >= f.chunks || int64(len(body)) != want {
		jsonOut(w, 422, map[string]string{"error": "bad_chunk_size"})
		return
	}
	if old, ok := f.parts[n]; ok {
		if string(old) != string(body) {
			jsonOut(w, 409, map[string]string{"error": "chunk_conflict"})
			return
		}
		jsonOut(w, 200, map[string]any{"n": n, "status": "already_stored"})
		return
	}
	f.parts[n] = body
	jsonOut(w, 200, map[string]any{"n": n, "status": "stored"})
}

func (s *fakeFulls) complete_(f *srvFull) (int, any) {
	if f.status == "complete" {
		return 200, map[string]any{"id": f.id, "status": "complete", "sha256": f.sha, "received_at": time.Now().UTC().Format(time.RFC3339)}
	}
	var missing []int
	for n := 0; n < f.chunks; n++ {
		if _, ok := f.parts[n]; !ok {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return 409, map[string]any{"error": "missing_chunks", "missing": missing}
	}
	var all []byte
	for n := 0; n < f.chunks; n++ {
		all = append(all, f.parts[n]...)
	}
	sum := sha256.Sum256(all)
	if s.badCompleteSha || hex.EncodeToString(sum[:]) != f.sha {
		s.badCompleteSha = false
		f.status = "failed"
		return 422, map[string]string{"error": "sha_mismatch"}
	}
	f.joined, f.status = all, "complete"
	f.parts = map[int][]byte{}
	for n := 0; n < f.chunks; n++ {
		f.parts[n] = nil // chunks are "deleted" but still counted as received
	}
	s.runs++
	return 200, map[string]any{"id": f.id, "status": "complete", "sha256": f.sha, "received_at": time.Now().UTC().Format(time.RFC3339)}
}

func (s *fakeFulls) complete(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.find(r.PathValue("id"))
	if f == nil {
		jsonOut(w, 404, map[string]string{"error": "not_found"})
		return
	}
	st, v := s.complete_(f)
	jsonOut(w, st, v)
}

// download serves a restore file with Range support (8.8).
func (s *fakeFulls) download(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.dlRange = append(s.dlRange, r.Header.Get("Range"))
	data, ok := s.restores[r.PathValue("id")]
	cut := s.cutAt
	s.cutAt = 0
	forced, forcedN := s.dlStatus, s.dlStatusCt
	if forcedN > 0 {
		s.dlStatusCt--
	}
	s.mu.Unlock()
	if forced != 0 && forcedN > 0 {
		jsonOut(w, forced, map[string]string{"error": "forced"})
		return
	}
	if !ok {
		jsonOut(w, 404, map[string]string{"error": "not_found"})
		return
	}
	start := 0
	if rg := r.Header.Get("Range"); strings.HasPrefix(rg, "bytes=") {
		a := strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-")
		start, _ = strconv.Atoi(a)
		if start >= len(data) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(data)-1, len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)-start))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	}
	body := data[start:]
	if cut > 0 && cut < len(body) {
		w.Write(body[:cut])
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		panic(http.ErrAbortHandler)
	}
	w.Write(body)
}
