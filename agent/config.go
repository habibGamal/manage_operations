package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// Config is persisted at /etc/turbo-agent/config.json (0600).
type Config struct {
	OpsURL               string `json:"ops_url"`
	AppID                string `json:"app_id"`
	AppName              string `json:"app_name"`
	AgentKey             string `json:"agent_key"`
	CommandPublicKey     string `json:"command_public_key"`
	HeartbeatSeconds     int    `json:"heartbeat_seconds"`
	BusyHeartbeatSeconds int    `json:"busy_heartbeat_seconds"`
	PollSeconds          int    `json:"poll_seconds"`
	EnrolledAt           string `json:"enrolled_at"`
}

func (c *Config) withDefaults() {
	if c.HeartbeatSeconds <= 0 {
		c.HeartbeatSeconds = 60
	}
	if c.BusyHeartbeatSeconds <= 0 {
		c.BusyHeartbeatSeconds = 5
	}
	if c.PollSeconds <= 0 {
		c.PollSeconds = 2
	}
}

func loadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	c.withDefaults()
	return &c, nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

func saveConfig(path string, c *Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(b, '\n'), 0o600)
}
