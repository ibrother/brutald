package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadSourcesValidation(t *testing.T) {
	write := func(content string) string {
		p := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("missing sources fails", func(t *testing.T) {
		if _, err := Load(write(`default_mbps = 100`)); err == nil {
			t.Fatal("expected error when no sources configured")
		}
	})

	t.Run("unsupported source type fails", func(t *testing.T) {
		if _, err := Load(write(`
[[sources]]
type = "unknown"
address = "127.0.0.1:9090"
`)); err == nil {
			t.Fatal("expected error for unknown source type")
		}
	})

	t.Run("multi-source sing-box and xray valid with defaults", func(t *testing.T) {
		cfg, err := Load(write(`
[[sources]]
type = "sing-box"
address = "127.0.0.1:9090"
secret = "topsecret"
inbounds = ["vless-in"]

[[sources]]
type = "xray"
address = "127.0.0.1:8080"
`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.Sources) != 2 {
			t.Fatalf("sources count = %d, want 2", len(cfg.Sources))
		}
		if cfg.Sources[1].PollInterval.D() != 2*time.Second {
			t.Fatalf("default xray poll_interval = %v, want 2s", cfg.Sources[1].PollInterval.D())
		}
	})
}
