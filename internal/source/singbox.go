package source

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"brutald/internal/config"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protowire"
)

const singBoxSubscribeMethod = "/daemon.StartedService/SubscribeConnections"

// singBoxSource subscribes to sing-box 1.14+ native API StartedService.SubscribeConnections.
type singBoxSource struct {
	cfg      config.SourceConfig
	inbounds map[string]struct{}
	log      *slog.Logger
}

func newSingBox(cfg config.SourceConfig, log *slog.Logger) *singBoxSource {
	var allow map[string]struct{}
	if len(cfg.Inbounds) > 0 {
		allow = make(map[string]struct{}, len(cfg.Inbounds))
		for _, tag := range cfg.Inbounds {
			if tag != "" {
				allow[tag] = struct{}{}
			}
		}
	}
	return &singBoxSource{cfg: cfg, inbounds: allow, log: log}
}

func (s *singBoxSource) Name() string { return "sing-box(" + s.cfg.Address + ")" }

func (s *singBoxSource) Run(ctx context.Context, emit func(Event)) error {
	conn, err := dialGRPC(s.cfg)
	if err != nil {
		return fmt.Errorf("dial %s: %w", s.Name(), err)
	}
	defer conn.Close()

	backoff := time.Second
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			return nil
		}
		received, err := s.subscribeOnce(ctx, conn, emit)
		if ctx.Err() != nil {
			return nil
		}
		if received {
			backoff = time.Second
		}
		s.log.Warn("sing-box api stream disconnected, reconnecting",
			"source", s.Name(), "backoff", backoff, "err", err)
		if !sleepCtx(ctx, backoff) {
			return nil
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (s *singBoxSource) subscribeOnce(ctx context.Context, conn *grpc.ClientConn, emit func(Event)) (bool, error) {
	callCtx := ctx
	if s.cfg.Secret != "" {
		callCtx = metadata.AppendToOutgoingContext(callCtx, "authorization", "Bearer "+s.cfg.Secret)
	}

	desc := &grpc.StreamDesc{
		StreamName:    "SubscribeConnections",
		ServerStreams: true,
	}
	stream, err := conn.NewStream(callCtx, desc, singBoxSubscribeMethod)
	if err != nil {
		return false, err
	}

	// Pass a large traffic-update interval so sing-box suppresses periodic byte-delta
	// updates while still pushing CONNECTION_EVENT_NEW immediately on every new connection.
	req := rawBytes(encodeSubscribeConnectionsRequest(time.Hour))
	if err := stream.SendMsg(&req); err != nil {
		return false, err
	}
	if err := stream.CloseSend(); err != nil {
		return false, err
	}

	s.log.Info("subscribed to sing-box api", "source", s.Name())
	received := false
	for {
		var resp rawBytes
		if err := stream.RecvMsg(&resp); err != nil {
			if err == io.EOF {
				return received, io.EOF
			}
			return received, err
		}
		received = true
		events, err := decodeConnectionEvents(resp)
		if err != nil {
			s.log.Warn("decode sing-box connection events failed", "source", s.Name(), "err", err)
			continue
		}
		for _, ce := range events {
			// 0 == CONNECTION_EVENT_NEW
			if ce.eventType != 0 || !ce.hasConn {
				continue
			}
			c := ce.conn
			if c.user == "" {
				continue
			}
			if len(s.inbounds) > 0 {
				if _, ok := s.inbounds[c.inbound]; !ok {
					continue
				}
			}
			addr, ok := parseAddr(c.source)
			if !ok {
				continue
			}
			var ts time.Time
			ms := max(c.createdAt, c.closedAt)
			if ms > 0 {
				ts = time.UnixMilli(ms)
			}
			emit(Event{User: c.user, Addr: addr, Time: ts})
		}
	}
}

// Protobuf wire helpers matching SagerNet/sing-box daemon/started_service.proto.

type sbConn struct {
	inbound   string
	source    string
	user      string
	createdAt int64
	closedAt  int64
}

type sbConnEvent struct {
	eventType int32
	hasConn   bool
	conn      sbConn
}

func encodeSubscribeConnectionsRequest(interval time.Duration) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(interval))
	return b
}

func decodeConnectionEvents(b []byte) ([]sbConnEvent, error) {
	var out []sbConnEvent
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]
		if num == 1 && typ == protowire.BytesType {
			raw, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			ev, err := decodeConnectionEvent(raw)
			if err != nil {
				return nil, err
			}
			out = append(out, ev)
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return nil, protowire.ParseError(m)
		}
		b = b[m:]
	}
	return out, nil
}

func decodeConnectionEvent(b []byte) (sbConnEvent, error) {
	var ev sbConnEvent
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return ev, protowire.ParseError(n)
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return ev, protowire.ParseError(m)
			}
			ev.eventType = int32(v)
			b = b[m:]
		case num == 3 && typ == protowire.BytesType:
			raw, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return ev, protowire.ParseError(m)
			}
			b = b[m:]
			c, err := decodeConnection(raw)
			if err != nil {
				return ev, err
			}
			ev.hasConn = true
			ev.conn = c
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return ev, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return ev, nil
}

func decodeConnection(b []byte) (sbConn, error) {
	var c sbConn
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return c, protowire.ParseError(n)
		}
		b = b[n:]
		switch {
		case num == 2 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return c, protowire.ParseError(m)
			}
			c.inbound = v
			b = b[m:]
		case num == 6 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return c, protowire.ParseError(m)
			}
			c.source = v
			b = b[m:]
		case num == 10 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return c, protowire.ParseError(m)
			}
			c.user = v
			b = b[m:]
		case num == 12 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return c, protowire.ParseError(m)
			}
			c.createdAt = int64(v)
			b = b[m:]
		case num == 13 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return c, protowire.ParseError(m)
			}
			c.closedAt = int64(v)
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return c, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return c, nil
}
