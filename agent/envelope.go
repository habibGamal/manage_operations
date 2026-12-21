package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

// Envelope is the signed command as served by GET /commands/next.
type Envelope struct {
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}

// Command is the decoded payload.
type Command struct {
	ID        string          `json:"id"`
	AppID     string          `json:"app_id"`
	Type      string          `json:"type"`
	Args      json.RawMessage `json:"args"`
	IssuedAt  string          `json:"issued_at"`
	ExpiresAt string          `json:"expires_at"`
}

// RejectError means the command must be reported as rejected and not executed.
// CommandID may be empty when the payload could not even be parsed.
type RejectError struct {
	CommandID string
	Reason    string
}

func (e *RejectError) Error() string { return e.Reason }

var knownTypes = map[string]bool{
	"deploy": true, "ping": true,
	"backup.enable": true, "backup.disable": true, "backup.now": true, "backup.apply_config": true,
	"backup.full_now": true, "backup.restore": true, "backup.verify": true,
}

// VerifyEnvelope applies the contract's validation, in order: signature,
// app_id, expiry, replay, type.
func VerifyEnvelope(env Envelope, pub ed25519.PublicKey, appID string, now time.Time, seen *SeenStore) (*Command, *RejectError) {
	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		return nil, &RejectError{Reason: "payload is not valid base64"}
	}
	var cmd Command
	parseErr := json.Unmarshal(payload, &cmd)
	id := ""
	if parseErr == nil {
		id = cmd.ID
	}
	sig, err := base64.StdEncoding.DecodeString(env.Signature)
	if err != nil || len(pub) != ed25519.PublicKeySize || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, payload, sig) {
		return nil, &RejectError{CommandID: id, Reason: "signature verification failed"}
	}
	if parseErr != nil || cmd.ID == "" {
		return nil, &RejectError{CommandID: id, Reason: "payload is not a valid command"}
	}
	if cmd.AppID != appID {
		return &cmd, &RejectError{CommandID: id, Reason: fmt.Sprintf("command is for app_id %q, not this agent", cmd.AppID)}
	}
	exp, err := time.Parse(time.RFC3339, cmd.ExpiresAt)
	if err != nil {
		return &cmd, &RejectError{CommandID: id, Reason: "invalid expires_at"}
	}
	if !now.Before(exp) {
		return &cmd, &RejectError{CommandID: id, Reason: "command expired at " + cmd.ExpiresAt}
	}
	if seen != nil && seen.Has(cmd.ID) {
		return &cmd, &RejectError{CommandID: id, Reason: "command id was already executed (replay)"}
	}
	if !knownTypes[cmd.Type] {
		return &cmd, &RejectError{CommandID: id, Reason: fmt.Sprintf("unknown command type %q", cmd.Type)}
	}
	return &cmd, nil
}

const seenLimit = 500

// SeenStore persists the last 500 executed command ids in seen.json.
type SeenStore struct {
	mu   sync.Mutex
	path string
	ids  []string
}

func LoadSeen(path string) *SeenStore {
	s := &SeenStore{path: path}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &s.ids)
	}
	if len(s.ids) > seenLimit {
		s.ids = s.ids[len(s.ids)-seenLimit:]
	}
	return s
}

func (s *SeenStore) Has(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.ids {
		if x == id {
			return true
		}
	}
	return false
}

func (s *SeenStore) Add(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ids = append(s.ids, id)
	if len(s.ids) > seenLimit {
		s.ids = s.ids[len(s.ids)-seenLimit:]
	}
	b, _ := json.Marshal(s.ids)
	return writeFileAtomic(s.path, b, 0o600)
}
