// Package config loads and validates the brutald TOML configuration.
package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Duration is a time.Duration that decodes from strings like "24h".
type Duration time.Duration

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

func (d Duration) D() time.Duration { return time.Duration(d) }

type SourceConfig struct {
	Type         string   `toml:"type"`          // "sing-box" or "xray"
	Address      string   `toml:"address"`       // e.g. "127.0.0.1:9090" or "unix:///run/sing-box/api.sock"
	Secret       string   `toml:"secret"`        // optional Bearer token (sing-box)
	TLS          bool     `toml:"tls"`           // enable TLS for gRPC
	TLSInsecure  bool     `toml:"tls_insecure"`  // skip TLS certificate verification
	ServerName   string   `toml:"server_name"`   // optional TLS SNI override
	Inbounds     []string `toml:"inbounds"`      // optional inbound tag allowlist (sing-box)
	PollInterval Duration `toml:"poll_interval"` // polling interval (xray; default 2s)
}

type Config struct {
	DBPath            string             `toml:"db_path"`
	ProcPath          string             `toml:"proc_path"`
	DefaultMbps       float64            `toml:"default_mbps"`
	TTL               Duration           `toml:"ttl"`
	ReconcileInterval Duration           `toml:"reconcile_interval"`
	RenewBefore       Duration           `toml:"renew_before"`
	ManageRoute       bool               `toml:"manage_route"`
	Gain              uint32             `toml:"gain"` // tenths; 0 = kernel default
	Lock              bool               `toml:"lock"`
	Sources           []SourceConfig     `toml:"sources"`
	Users             map[string]float64 `toml:"users"` // user -> Mbps
}

func defaults() *Config {
	return &Config{
		DBPath:            "/var/lib/brutald/brutald.db",
		ProcPath:          "/proc/net/tcp_brutal/rules",
		DefaultMbps:       100,
		TTL:               Duration(24 * time.Hour),
		ReconcileInterval: Duration(30 * time.Second),
		RenewBefore:       Duration(time.Hour),
		ManageRoute:       true,
		Lock:              true,
	}
}

func Load(path string) (*Config, error) {
	c := defaults()
	if _, err := toml.DecodeFile(path, c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) validate() error {
	if c.DefaultMbps <= 0 {
		return fmt.Errorf("default_mbps must be > 0")
	}
	for u, v := range c.Users {
		if v <= 0 {
			return fmt.Errorf("users.%q: mbps must be > 0", u)
		}
	}
	if c.TTL.D() < time.Minute {
		return fmt.Errorf("ttl must be >= 1m")
	}
	if c.ReconcileInterval.D() < time.Second {
		return fmt.Errorf("reconcile_interval must be >= 1s")
	}
	if c.RenewBefore.D() <= 0 || c.RenewBefore.D() > c.TTL.D() {
		return fmt.Errorf("renew_before must be > 0 and <= ttl")
	}
	if c.DBPath == "" || c.ProcPath == "" {
		return fmt.Errorf("db_path and proc_path must be set")
	}
	if len(c.Sources) == 0 {
		return fmt.Errorf("at least one [[sources]] entry must be configured")
	}
	for i := range c.Sources {
		s := &c.Sources[i]
		s.Type = strings.ToLower(strings.TrimSpace(s.Type))
		s.Address = strings.TrimSpace(s.Address)
		if s.Address == "" {
			return fmt.Errorf("sources[%d]: address must be set", i)
		}
		switch s.Type {
		case "sing-box":
		case "xray":
			if s.PollInterval == 0 {
				s.PollInterval = Duration(2 * time.Second)
			}
			if s.PollInterval.D() < 500*time.Millisecond {
				return fmt.Errorf("sources[%d]: poll_interval must be >= 500ms", i)
			}
		default:
			return fmt.Errorf("sources[%d]: unsupported type %q (supported: \"sing-box\", \"xray\")", i, s.Type)
		}
	}
	return nil
}

// RateBps returns the pacing rate in bytes/second for a user.
func (c *Config) RateBps(user string) uint64 {
	mbps, ok := c.Users[user]
	if !ok {
		mbps = c.DefaultMbps
	}
	return uint64(mbps * 125000) // Mbit/s -> byte/s
}
