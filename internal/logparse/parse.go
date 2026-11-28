// Package logparse extracts the two kinds of sing-box log lines brutald cares about.
//
//	... [ID 0ms] inbound/vless[0]: inbound connection from 1.2.3.4:5555      -> KindFrom
//	... [ID 190ms] inbound/vless[0]: [user] inbound connection to host:443  -> KindUser
//
// The same ID on both lines proves the connection belongs to an authenticated user.
package logparse

import (
	"bytes"
	"net/netip"
	"time"
)

type Kind uint8

const (
	KindFrom Kind = iota + 1
	KindUser
)

type Event struct {
	Kind   Kind
	ConnID uint64
	Addr   netip.Addr // KindFrom
	User   string     // KindUser
	Time   time.Time  // KindUser; zero if unparsable
}

var (
	inboundTag  = []byte("inbound/")
	sepColon    = []byte(": ")
	fromMsg     = []byte("inbound connection from ")
	inboundWord = []byte("inbound ")
)

const timeLayout = "-0700 2006-01-02 15:04:05"

// Parse returns ok=false for every line that is not of interest.
func Parse(line []byte) (Event, bool) {
	i := bytes.IndexByte(line, '[')
	if i < 0 {
		return Event{}, false
	}
	j := bytes.IndexByte(line[i:], ']')
	if j < 0 {
		return Event{}, false
	}
	hdr := line[i+1 : i+j]
	sp := bytes.IndexByte(hdr, ' ')
	if sp <= 0 {
		return Event{}, false
	}
	id, ok := parseUint(hdr[:sp])
	if !ok {
		return Event{}, false
	}
	rest := bytes.TrimLeft(line[i+j+1:], " ")
	if !bytes.HasPrefix(rest, inboundTag) {
		return Event{}, false
	}
	k := bytes.Index(rest, sepColon)
	if k < 0 {
		return Event{}, false
	}
	msg := rest[k+2:]

	switch {
	case bytes.HasPrefix(msg, fromMsg):
		ap, err := netip.ParseAddrPort(string(bytes.TrimSpace(msg[len(fromMsg):])))
		if err != nil {
			return Event{}, false
		}
		return Event{Kind: KindFrom, ConnID: id, Addr: ap.Addr().Unmap()}, true

	case len(msg) > 2 && msg[0] == '[':
		e := bytes.IndexByte(msg, ']')
		if e < 2 {
			return Event{}, false
		}
		after := bytes.TrimLeft(msg[e+1:], " ")
		if !bytes.HasPrefix(after, inboundWord) {
			return Event{}, false
		}
		return Event{Kind: KindUser, ConnID: id, User: string(msg[1:e]), Time: parseTime(line)}, true
	}
	return Event{}, false
}

func parseTime(line []byte) time.Time {
	const n = len("+0000 2006-01-02 15:04:05")
	if len(line) < n {
		return time.Time{}
	}
	t, err := time.Parse(timeLayout, string(line[:n]))
	if err != nil {
		return time.Time{}
	}
	return t
}

func parseUint(b []byte) (uint64, bool) {
	if len(b) == 0 || len(b) > 20 {
		return 0, false
	}
	var v uint64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + uint64(c-'0')
	}
	return v, true
}
