package source

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"brutald/internal/config"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
)

func discardLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func startMockGRPC(t *testing.T, handler grpc.StreamHandler) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(
		grpc.ForceServerCodecV2(rawCodec{}),
		grpc.UnknownServiceHandler(handler),
	)
	go srv.Serve(lis)
	t.Cleanup(func() {
		srv.Stop()
		lis.Close()
	})
	return lis.Addr().String()
}

func encodeSBConn(inbound, src, user string, createdMs, closedMs int64) []byte {
	var b []byte
	if inbound != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, inbound)
	}
	if src != "" {
		b = protowire.AppendTag(b, 6, protowire.BytesType)
		b = protowire.AppendString(b, src)
	}
	if user != "" {
		b = protowire.AppendTag(b, 10, protowire.BytesType)
		b = protowire.AppendString(b, user)
	}
	if createdMs != 0 {
		b = protowire.AppendTag(b, 12, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(createdMs))
	}
	if closedMs != 0 {
		b = protowire.AppendTag(b, 13, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(closedMs))
	}
	return b
}

func encodeSBEvent(evType int32, conn []byte) []byte {
	var b []byte
	if evType != 0 {
		b = protowire.AppendTag(b, 1, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(evType))
	}
	if len(conn) > 0 {
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendBytes(b, conn)
	}
	return b
}

func encodeSBEvents(events ...[]byte) rawBytes {
	var b []byte
	for _, ev := range events {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendBytes(b, ev)
	}
	return rawBytes(b)
}

func TestSingBoxSourceStreamAuthAndFiltering(t *testing.T) {
	const wantSecret = "s3cr3t"
	t1 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	t2 := t1.Add(10 * time.Second)

	addr := startMockGRPC(t, func(_ any, stream grpc.ServerStream) error {
		method, _ := grpc.MethodFromServerStream(stream)
		if method != singBoxSubscribeMethod {
			return status.Errorf(codes.Unimplemented, "unexpected method %s", method)
		}
		md, ok := metadata.FromIncomingContext(stream.Context())
		if !ok || len(md.Get("authorization")) == 0 || md.Get("authorization")[0] != "Bearer "+wantSecret {
			return status.Error(codes.Unauthenticated, "bad secret")
		}
		var req rawBytes
		if err := stream.RecvMsg(&req); err != nil {
			return err
		}

		// Batch 1: valid IPv4 user, unauthenticated user (ignored), wrong inbound (ignored), UPDATE event (ignored)
		msg1 := encodeSBEvents(
			encodeSBEvent(0, encodeSBConn("vless-in", "198.51.100.10:44321", "alice", t1.UnixMilli(), 0)),
			encodeSBEvent(0, encodeSBConn("vless-in", "198.51.100.11:12345", "", t1.UnixMilli(), 0)),
			encodeSBEvent(0, encodeSBConn("other-in", "198.51.100.12:12345", "bob", t1.UnixMilli(), 0)),
			encodeSBEvent(1, encodeSBConn("vless-in", "198.51.100.13:12345", "charlie", t1.UnixMilli(), 0)),
		)
		if err := stream.SendMsg(&msg1); err != nil {
			return err
		}

		// Batch 2: closed-connection snapshot with IPv6 and closedAt > createdAt
		msg2 := encodeSBEvents(
			encodeSBEvent(0, encodeSBConn("vless-in", "[2001:db8::42]:55555", "vip", t1.UnixMilli(), t2.UnixMilli())),
		)
		if err := stream.SendMsg(&msg2); err != nil {
			return err
		}

		<-stream.Context().Done()
		return stream.Context().Err()
	})

	src, err := New(config.SourceConfig{
		Type:     "sing-box",
		Address:  addr,
		Secret:   wantSecret,
		Inbounds: []string{"vless-in"},
	}, discardLog())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var mu sync.Mutex
	var got []Event
	doneCh := make(chan struct{})

	go func() {
		_ = src.Run(ctx, func(ev Event) {
			mu.Lock()
			got = append(got, ev)
			if len(got) == 2 {
				cancel()
			}
			mu.Unlock()
		})
		close(doneCh)
	}()

	<-doneCh
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(got), got)
	}
	if got[0].User != "alice" || got[0].Addr != netip.MustParseAddr("198.51.100.10") || !got[0].Time.Equal(t1) {
		t.Fatalf("event[0] = %+v", got[0])
	}
	if got[1].User != "vip" || got[1].Addr != netip.MustParseAddr("2001:db8::42") || !got[1].Time.Equal(t2) {
		t.Fatalf("event[1] = %+v", got[1])
	}
}

func encodeXrayIPEntry(ip string, lastSeen int64) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendString(b, ip)
	b = protowire.AppendTag(b, 2, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(lastSeen))
	return b
}

func encodeXrayUserStat(email string, entries ...[]byte) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendString(b, email)
	for _, e := range entries {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendBytes(b, e)
	}
	return b
}

func TestXraySourceGetUsersStats(t *testing.T) {
	ts := time.Date(2026, 12, 6, 15, 30, 0, 0, time.UTC)

	addr := startMockGRPC(t, func(_ any, stream grpc.ServerStream) error {
		method, _ := grpc.MethodFromServerStream(stream)
		if method != xrayGetUsersStatsMethod {
			return status.Errorf(codes.Unimplemented, "unexpected %s", method)
		}
		var req rawBytes
		if err := stream.RecvMsg(&req); err != nil {
			return err
		}
		var respBytes []byte
		u1 := encodeXrayUserStat("alice@example.com",
			encodeXrayIPEntry("203.0.113.7", ts.Unix()),
			encodeXrayIPEntry("[2001:db8::7]", ts.Unix()),
		)
		respBytes = protowire.AppendTag(respBytes, 1, protowire.BytesType)
		respBytes = protowire.AppendBytes(respBytes, u1)
		resp := rawBytes(respBytes)
		return stream.SendMsg(&resp)
	})

	src, err := New(config.SourceConfig{
		Type:         "xray",
		Address:      addr,
		PollInterval: config.Duration(500 * time.Millisecond),
	}, discardLog())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var mu sync.Mutex
	var got []Event
	doneCh := make(chan struct{})
	go func() {
		_ = src.Run(ctx, func(ev Event) {
			mu.Lock()
			got = append(got, ev)
			if len(got) == 2 {
				cancel()
			}
			mu.Unlock()
		})
		close(doneCh)
	}()

	<-doneCh
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(got), got)
	}
	if got[0].User != "alice@example.com" || got[0].Addr != netip.MustParseAddr("203.0.113.7") || !got[0].Time.Equal(ts) {
		t.Fatalf("event[0] = %+v", got[0])
	}
	if got[1].User != "alice@example.com" || got[1].Addr != netip.MustParseAddr("2001:db8::7") || !got[1].Time.Equal(ts) {
		t.Fatalf("event[1] = %+v", got[1])
	}
}

func TestXraySourceLegacyFallback(t *testing.T) {
	ts := time.Date(2026, 12, 6, 16, 0, 0, 0, time.UTC)

	addr := startMockGRPC(t, func(_ any, stream grpc.ServerStream) error {
		method, _ := grpc.MethodFromServerStream(stream)
		var req rawBytes
		if err := stream.RecvMsg(&req); err != nil {
			return err
		}
		switch method {
		case xrayGetUsersStatsMethod:
			return status.Error(codes.Unimplemented, "older xray")
		case xrayGetAllOnlineUsersMethod:
			var b []byte
			b = protowire.AppendTag(b, 1, protowire.BytesType)
			b = protowire.AppendString(b, "user>>>bob>>>online")
			resp := rawBytes(b)
			return stream.SendMsg(&resp)
		case xrayGetStatsOnlineIPListMethod:
			var b []byte
			b = protowire.AppendTag(b, 1, protowire.BytesType)
			b = protowire.AppendString(b, "user>>>bob>>>online")
			b = protowire.AppendTag(b, 2, protowire.BytesType)
			b = protowire.AppendBytes(b, encodeXrayIPEntry("198.51.100.99", ts.Unix()))
			resp := rawBytes(b)
			return stream.SendMsg(&resp)
		default:
			return status.Errorf(codes.Unimplemented, "unexpected %s", method)
		}
	})

	src, err := New(config.SourceConfig{
		Type:         "xray",
		Address:      addr,
		PollInterval: config.Duration(500 * time.Millisecond),
	}, discardLog())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var mu sync.Mutex
	var got []Event
	doneCh := make(chan struct{})
	go func() {
		_ = src.Run(ctx, func(ev Event) {
			mu.Lock()
			got = append(got, ev)
			cancel()
			mu.Unlock()
		})
		close(doneCh)
	}()

	<-doneCh
	if len(got) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(got), got)
	}
	if got[0].User != "bob" || got[0].Addr != netip.MustParseAddr("198.51.100.99") || !got[0].Time.Equal(ts) {
		t.Fatalf("event[0] = %+v", got[0])
	}
}
