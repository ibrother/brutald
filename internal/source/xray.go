package source

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"brutald/internal/config"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
)

const (
	xrayGetUsersStatsMethod        = "/xray.app.stats.command.StatsService/GetUsersStats"
	xrayGetAllOnlineUsersMethod    = "/xray.app.stats.command.StatsService/GetAllOnlineUsers"
	xrayGetStatsOnlineIPListMethod = "/xray.app.stats.command.StatsService/GetStatsOnlineIpList"
)

// xraySource polls Xray-core's gRPC StatsService for online authenticated user IPs.
// It prefers the single-RPC GetUsersStats endpoint and automatically falls back to
// GetAllOnlineUsers + GetStatsOnlineIpList on older Xray-core versions.
type xraySource struct {
	cfg           config.SourceConfig
	log           *slog.Logger
	useLegacyAPIs bool
}

func newXray(cfg config.SourceConfig, log *slog.Logger) *xraySource {
	return &xraySource{cfg: cfg, log: log}
}

func (x *xraySource) Name() string { return "xray(" + x.cfg.Address + ")" }

func (x *xraySource) Run(ctx context.Context, emit func(Event)) error {
	conn, err := dialGRPC(x.cfg)
	if err != nil {
		return fmt.Errorf("dial %s: %w", x.Name(), err)
	}
	defer conn.Close()

	interval := x.cfg.PollInterval.D()
	if interval <= 0 {
		interval = 2 * time.Second
	}

	x.log.Info("polling xray stats api", "source", x.Name(), "interval", interval)
	connected := false

	poll := func() {
		callCtx, cancel := context.WithTimeout(ctx, max(5*time.Second, interval))
		defer cancel()

		users, err := x.fetch(callCtx, conn)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if connected {
				x.log.Warn("xray api poll failed", "source", x.Name(), "err", err)
				connected = false
			} else {
				x.log.Debug("xray api still unreachable", "source", x.Name(), "err", err)
			}
			return
		}
		if !connected {
			x.log.Info("connected to xray stats api", "source", x.Name())
			connected = true
		}
		for _, u := range users {
			if u.email == "" {
				continue
			}
			for _, ipEnt := range u.ips {
				addr, ok := parseAddr(ipEnt.ip)
				if !ok {
					continue
				}
				var ts time.Time
				if ipEnt.lastSeen > 0 {
					ts = time.Unix(ipEnt.lastSeen, 0)
				}
				emit(Event{User: u.email, Addr: addr, Time: ts})
			}
		}
	}

	poll()
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tk.C:
			poll()
		}
	}
}

type xrayIP struct {
	ip       string
	lastSeen int64
}

type xrayUser struct {
	email string
	ips   []xrayIP
}

func (x *xraySource) fetch(ctx context.Context, conn *grpc.ClientConn) ([]xrayUser, error) {
	if !x.useLegacyAPIs {
		var req, resp rawBytes
		err := conn.Invoke(ctx, xrayGetUsersStatsMethod, &req, &resp)
		if err == nil {
			return decodeGetUsersStatsResponse(resp)
		}
		if status.Code(err) != codes.Unimplemented {
			return nil, err
		}
		x.log.Info("xray GetUsersStats unsupported, falling back to GetAllOnlineUsers + GetStatsOnlineIpList",
			"source", x.Name())
		x.useLegacyAPIs = true
	}
	return x.fetchLegacy(ctx, conn)
}

func (x *xraySource) fetchLegacy(ctx context.Context, conn *grpc.ClientConn) ([]xrayUser, error) {
	var req, resp rawBytes
	if err := conn.Invoke(ctx, xrayGetAllOnlineUsersMethod, &req, &resp); err != nil {
		return nil, err
	}
	statNames, err := decodeGetAllOnlineUsersResponse(resp)
	if err != nil {
		return nil, err
	}
	out := make([]xrayUser, 0, len(statNames))
	for _, rawName := range statNames {
		statName, email := normalizeXrayOnlineName(rawName)
		if email == "" {
			continue
		}
		ipReq := rawBytes(encodeGetStatsRequest(statName))
		var ipResp rawBytes
		if err := conn.Invoke(ctx, xrayGetStatsOnlineIPListMethod, &ipReq, &ipResp); err != nil {
			if status.Code(err) == codes.NotFound {
				continue // user went offline between the two RPCs
			}
			return nil, err
		}
		ips, err := decodeGetStatsOnlineIPListResponse(ipResp)
		if err != nil {
			return nil, err
		}
		out = append(out, xrayUser{email: email, ips: ips})
	}
	return out, nil
}

func normalizeXrayOnlineName(s string) (statName, email string) {
	if strings.HasPrefix(s, "user>>>") && strings.HasSuffix(s, ">>>online") {
		inner := strings.TrimPrefix(s, "user>>>")
		inner = strings.TrimSuffix(inner, ">>>online")
		return s, inner
	}
	if s == "" {
		return "", ""
	}
	return "user>>>" + s + ">>>online", s
}

// Protobuf wire helpers matching XTLS/Xray-core app/stats/command/command.proto.

func encodeGetStatsRequest(name string) []byte {
	var b []byte
	if name != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, name)
	}
	return b
}

func decodeGetUsersStatsResponse(b []byte) ([]xrayUser, error) {
	var out []xrayUser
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
			u, err := decodeUserStat(raw)
			if err != nil {
				return nil, err
			}
			out = append(out, u)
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

func decodeUserStat(b []byte) (xrayUser, error) {
	var u xrayUser
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return u, protowire.ParseError(n)
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return u, protowire.ParseError(m)
			}
			u.email = v
			b = b[m:]
		case num == 2 && typ == protowire.BytesType:
			raw, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return u, protowire.ParseError(m)
			}
			b = b[m:]
			ent, err := decodeOnlineIPEntry(raw)
			if err != nil {
				return u, err
			}
			u.ips = append(u.ips, ent)
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return u, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return u, nil
}

func decodeOnlineIPEntry(b []byte) (xrayIP, error) {
	var ent xrayIP
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return ent, protowire.ParseError(n)
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return ent, protowire.ParseError(m)
			}
			ent.ip = v
			b = b[m:]
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return ent, protowire.ParseError(m)
			}
			ent.lastSeen = int64(v)
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return ent, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return ent, nil
}

func decodeGetAllOnlineUsersResponse(b []byte) ([]string, error) {
	var out []string
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]
		if num == 1 && typ == protowire.BytesType {
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			out = append(out, v)
			b = b[m:]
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

func decodeGetStatsOnlineIPListResponse(b []byte) ([]xrayIP, error) {
	var out []xrayIP
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]
		if num == 2 && typ == protowire.BytesType {
			raw, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			// map<string, int64> entry has identical wire layout to OnlineIPEntry (field 1=string, field 2=int64).
			ent, err := decodeOnlineIPEntry(raw)
			if err != nil {
				return nil, err
			}
			out = append(out, ent)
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
