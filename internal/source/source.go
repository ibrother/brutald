// Package source streams or polls authenticated (user, client IP) observations
// from upstream proxy APIs (sing-box 1.14+ native API and Xray StatsService).
package source

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"brutald/internal/config"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/mem"
)

// Event represents an authenticated user activity observed from a client IP.
type Event struct {
	User string
	Addr netip.Addr
	Time time.Time // zero means "now"
}

// Source produces authenticated client observations until ctx is cancelled.
type Source interface {
	Name() string
	Run(ctx context.Context, emit func(Event)) error
}

// New constructs a Source from configuration.
func New(cfg config.SourceConfig, log *slog.Logger) (Source, error) {
	switch cfg.Type {
	case "sing-box":
		return newSingBox(cfg, log), nil
	case "xray":
		return newXray(cfg, log), nil
	default:
		return nil, fmt.Errorf("unsupported source type %q", cfg.Type)
	}
}

// rawBytes holds protobuf wire bytes for zero-boilerplate gRPC calls.
type rawBytes []byte

type rawCodec struct{}

func (rawCodec) Name() string { return "proto" }

func (rawCodec) Marshal(v any) (mem.BufferSlice, error) {
	b, ok := v.(*rawBytes)
	if !ok {
		return nil, fmt.Errorf("rawCodec: expected *rawBytes, got %T", v)
	}
	if len(*b) == 0 {
		return nil, nil
	}
	return mem.BufferSlice{mem.SliceBuffer(*b)}, nil
}

func (rawCodec) Unmarshal(data mem.BufferSlice, v any) error {
	b, ok := v.(*rawBytes)
	if !ok {
		return fmt.Errorf("rawCodec: expected *rawBytes, got %T", v)
	}
	*b = data.Materialize()
	return nil
}

func dialGRPC(cfg config.SourceConfig) (*grpc.ClientConn, error) {
	var creds credentials.TransportCredentials
	if cfg.TLS {
		creds = credentials.NewTLS(&tls.Config{
			InsecureSkipVerify: cfg.TLSInsecure,
			ServerName:         cfg.ServerName,
		})
	} else {
		creds = insecure.NewCredentials()
	}

	target := cfg.Address
	if !strings.Contains(target, "://") {
		target = "passthrough:///" + target
	}
	return grpc.NewClient(
		target,
		grpc.WithTransportCredentials(creds),
		grpc.WithDefaultCallOptions(grpc.ForceCodecV2(rawCodec{})),
	)
}

// parseAddr parses an address formatted as "ip:port", "[ipv6]:port", "[ipv6]", or "ip".
func parseAddr(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Addr{}, false
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap(), true
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Unmap(), true
	}
	return netip.Addr{}, false
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
