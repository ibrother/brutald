package logparse

import (
	"net/netip"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		line string
		ok   bool
		ev   Event
	}{
		{"+0000 2026-11-19 08:05:10 INFO [258979661 0ms] inbound/vless[0]: inbound connection from 114.97.154.240:50934",
			true, Event{Kind: KindFrom, ConnID: 258979661, Addr: netip.MustParseAddr("114.97.154.240")}},
		{"+0000 2026-11-19 08:05:10 INFO [258979661 190ms] inbound/vless[0]: [i] inbound connection to www.gstatic.com:443",
			true, Event{Kind: KindUser, ConnID: 258979661, User: "i"}},
		{"+0000 2026-11-19 08:05:11 INFO [3884177234 181ms] inbound/vless[0]: [i] inbound packet connection to 8.8.8.8:53",
			true, Event{Kind: KindUser, ConnID: 3884177234, User: "i"}},
		{"+0000 2026-11-19 08:05:10 INFO [1 0ms] inbound/hysteria2[3]: inbound connection from [2001:db8::1]:443",
			true, Event{Kind: KindFrom, ConnID: 1, Addr: netip.MustParseAddr("2001:db8::1")}},
		{"+0000 2026-11-19 08:05:10 INFO [1 0ms] inbound/vless[0]: inbound connection from [::ffff:1.2.3.4]:443",
			true, Event{Kind: KindFrom, ConnID: 1, Addr: netip.MustParseAddr("1.2.3.4")}},
		// no match
		{"+0000 2026-11-19 08:05:10 INFO [258979661 191ms] outbound/socks[warp]: outbound connection to www.gstatic.com:443", false, Event{}},
		{"+0000 2026-11-19 08:05:11 ERROR [3884177234 356ms] inbound/vless[0]: process connection from 114.97.154.240:50944: mux connection closed: read frame header: EOF", false, Event{}},
		{"+0000 2026-11-19 08:05:21 ERROR [2505609334 30.1s] inbound/vless[0]: process connection from 114.97.154.240:53564: TLS handshake: REALITY: processed invalid connection", false, Event{}},
		{"garbage", false, Event{}},
		{"", false, Event{}},
		{"[abc 1ms] inbound/vless[0]: inbound connection from 1.2.3.4:1", false, Event{}},
	}
	for _, c := range cases {
		got, ok := Parse([]byte(c.line))
		if ok != c.ok {
			t.Errorf("%q: ok=%v want %v", c.line, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		got.Time = c.ev.Time
		if got != c.ev {
			t.Errorf("%q:\n got %+v\nwant %+v", c.line, got, c.ev)
		}
	}
}

func TestParseTime(t *testing.T) {
	ev, ok := Parse([]byte("+0000 2026-11-19 08:05:10 INFO [5 190ms] inbound/vless[0]: [i] inbound connection to x:443"))
	if !ok || ev.Time.IsZero() || ev.Time.UTC().Format("2006-01-02 15:04:05") != "2026-11-19 08:05:10" {
		t.Fatalf("bad time: %+v", ev)
	}
}

func TestConnTable(t *testing.T) {
	ct := NewConnTable(1<<62, 2)
	a := netip.MustParseAddr("1.1.1.1")
	ct.Put(1, a)
	ct.Put(2, a)
	ct.Put(3, a) // rotates: 1,2 -> prev
	for _, id := range []uint64{1, 2, 3} {
		if _, ok := ct.Get(id); !ok {
			t.Errorf("id %d missing", id)
		}
	}
	ct.Put(4, a)
	ct.Put(5, a) // rotates again: 1,2 dropped
	if _, ok := ct.Get(1); ok {
		t.Error("id 1 should be evicted")
	}
}

func BenchmarkParse(b *testing.B) {
	l := []byte("+0000 2026-11-19 08:05:10 INFO [258979661 190ms] inbound/vless[0]: [i] inbound connection to www.gstatic.com:443")
	for i := 0; i < b.N; i++ {
		Parse(l)
	}
}
