package daemon

import (
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"brutald/internal/config"
	"brutald/internal/kernel"
	"brutald/internal/source"
	"brutald/internal/store"
)

type fakeKernel struct {
	failDel bool
	rules   map[netip.Prefix]uint64
	routes  map[netip.Prefix]struct{}
}

func newFake() *fakeKernel {
	return &fakeKernel{rules: map[netip.Prefix]uint64{}, routes: map[netip.Prefix]struct{}{}}
}
func (k *fakeKernel) Add(r kernel.Rule) error { k.rules[r.Prefix] = r.Rate; return nil }
func (k *fakeKernel) Del(p netip.Prefix) error {
	if k.failDel {
		return errors.New("del failed")
	}
	delete(k.rules, p)
	return nil
}
func (k *fakeKernel) Read() ([]kernel.Rule, error) {
	var out []kernel.Rule
	for p, r := range k.rules {
		out = append(out, kernel.Rule{Prefix: p, Rate: r})
	}
	return out, nil
}
func (k *fakeKernel) Ensure(p netip.Prefix) error { k.routes[p] = struct{}{}; return nil }
func (k *fakeKernel) Remove(p netip.Prefix) error {
	delete(k.routes, p)
	return nil
}
func (k *fakeKernel) List() (map[netip.Prefix]struct{}, error) {
	m := map[netip.Prefix]struct{}{}
	for p := range k.routes {
		m[p] = struct{}{}
	}
	return m, nil
}

func setup(t *testing.T, users map[string]float64) (*Daemon, *fakeKernel, *store.Store, *time.Time) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cfg := &config.Config{DefaultMbps: 100, TTL: config.Duration(24 * time.Hour), Users: users}
	k := newFake()
	d := New(cfg, k, k, db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Date(2026, 11, 19, 8, 0, 0, 0, time.UTC)
	d.now = func() time.Time { return now }
	return d, k, db, &now
}

func ev(user string, addr netip.Addr) source.Event { return source.Event{User: user, Addr: addr} }

var (
	ipA = netip.MustParseAddr("114.97.154.240")
	pA  = netip.MustParsePrefix("114.97.154.240/32")
	ip6 = netip.MustParseAddr("2001:db8::1")
)

func TestDefaultAndCustomRate(t *testing.T) {
	d, k, _, _ := setup(t, map[string]float64{"vip": 300})
	d.Handle(ev("i", ipA))
	if k.rules[pA] != 12500000 {
		t.Fatalf("default rate = %d", k.rules[pA])
	}
	if _, ok := k.routes[pA]; !ok {
		t.Fatal("route not installed")
	}
	d.Handle(ev("vip", ip6))
	if got := k.rules[netip.MustParsePrefix("2001:db8::1/128")]; got != 37500000 {
		t.Fatalf("vip rate = %d", got)
	}
}

func TestNATUsesMaxAndLowersAfterExpiry(t *testing.T) {
	d, k, _, now := setup(t, map[string]float64{"vip": 300})
	d.Handle(ev("i", ipA))
	d.Handle(ev("vip", ipA))
	if k.rules[pA] != 37500000 {
		t.Fatalf("NAT rate should be max, got %d", k.rules[pA])
	}
	// vip goes quiet, i stays active
	*now = now.Add(23 * time.Hour)
	d.Handle(ev("i", ipA))
	*now = now.Add(2 * time.Hour)
	d.Tick(nil)
	if k.rules[pA] != 12500000 {
		t.Fatalf("rate should drop to default once vip expired, got %d", k.rules[pA])
	}
}

func TestExpiry(t *testing.T) {
	d, k, db, now := setup(t, nil)
	d.Handle(ev("i", ipA))
	d.Tick(nil)
	*now = now.Add(25 * time.Hour)
	d.Tick(nil)
	if len(k.rules) != 0 || len(k.routes) != 0 {
		t.Fatalf("rule/route should be removed: %v %v", k.rules, k.routes)
	}
	if rows, _ := db.All(); len(rows) != 0 {
		t.Fatalf("db should be empty: %v", rows)
	}
}

func TestRestoreWhenKernelEmpty(t *testing.T) {
	d, k, db, _ := setup(t, nil)
	d.Handle(ev("i", ipA))
	d.Tick(nil)

	// "reboot": new daemon, empty kernel, same db
	d2, k2, _, _ := setup(t, nil)
	d2.db = db
	d2.rules, d2.routes = k2, k2
	if err := d2.Load(); err != nil {
		t.Fatal(err)
	}
	d2.Tick(nil)
	if k2.rules[pA] != 12500000 {
		t.Fatalf("not restored: %v", k2.rules)
	}
	if _, ok := k2.routes[pA]; !ok {
		t.Fatal("route not restored")
	}
	_ = k
}

func TestKernelWinsOnMismatch(t *testing.T) {
	d, k, db, _ := setup(t, nil)
	d.Handle(ev("i", ipA))
	d.Tick(nil)

	// someone changed the kernel behind our back
	k.rules[pA] = 5000000
	other := netip.MustParsePrefix("203.0.113.0/24")
	k.rules[other] = 1250000
	d.Tick(nil)

	snap := d.Snapshot()
	if snap[pA] != 5000000 || snap[other] != 1250000 || len(snap) != 2 {
		t.Fatalf("local did not adopt kernel: %v", snap)
	}
	if k.rules[pA] != 5000000 {
		t.Fatal("kernel must not be overwritten")
	}
	rows, _ := db.All()
	if len(rows) != 2 {
		t.Fatalf("db not synced: %v", rows)
	}
	// non-host rule is pinned: survives expiry
	d.now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	d.Tick(nil)
	if _, ok := k.rules[other]; !ok {
		t.Fatal("pinned rule must not expire")
	}
}

func TestIgnoresBadAddrsAndStaleHistory(t *testing.T) {
	d, k, _, _ := setup(t, nil)
	d.Handle(ev("i", netip.MustParseAddr("127.0.0.1")))
	d.Handle(ev("i", netip.Addr{}))
	d.Handle(ev("", ipA))
	old := ev("i", ipA)
	old.Time = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	d.Handle(old)
	if len(k.rules) != 0 {
		t.Fatalf("unexpected rules: %v", k.rules)
	}
}

type countDB struct {
	Persister
	replaces int
}

func (c *countDB) Replace(r []store.Row) error { c.replaces++; return c.Persister.Replace(r) }

func TestFailedKernelDeleteDoesNotResurrect(t *testing.T) {
	d, k, _, now := setup(t, nil)
	d.Handle(ev("i", ipA))
	d.Tick(nil)
	*now = now.Add(25 * time.Hour)

	k.failDel = true
	d.Tick(nil)
	d.Tick(nil) // reconcile must not adopt the stale rule with a fresh TTL
	if _, ok := k.rules[pA]; !ok {
		t.Fatal("kernel rule should still be there while del fails")
	}
	k.failDel = false
	d.Tick(nil) // retry succeeds
	if len(k.rules) != 0 || len(d.Snapshot()) != 0 {
		t.Fatalf("expired rule was resurrected: kernel=%v local=%v", k.rules, d.Snapshot())
	}
}

func TestRenewOnlyWhenOnDiskLifetimeIsNearlyUp(t *testing.T) {
	d, _, db, now := setup(t, nil) // ttl 24h
	d.cfg.RenewBefore = config.Duration(time.Hour)
	c := &countDB{Persister: d.db}
	d.db = c

	d.Handle(ev("i", ipA))
	d.Tick(nil)
	if c.replaces != 1 {
		t.Fatalf("creation must be written immediately, replaces=%d", c.replaces)
	}
	for h := 1; h <= 22; h++ { // busy IP, one connection per hour
		*now = now.Add(time.Hour)
		d.Handle(ev("i", ipA))
		d.Tick(nil)
	}
	if c.replaces != 1 {
		t.Fatalf("no write expected while >1h of on-disk lifetime is left, replaces=%d", c.replaces)
	}

	*now = now.Add(time.Hour) // on-disk lifetime is now exactly 1h
	d.Tick(nil)               // ...but no new connection yet: still nothing to renew
	if c.replaces != 1 {
		t.Fatalf("idle IP must not trigger a renewal, replaces=%d", c.replaces)
	}
	d.Handle(ev("i", ipA))
	d.Tick(nil)
	if c.replaces != 2 {
		t.Fatalf("renewal expected once lifetime <= renew_before and IP is active, replaces=%d", c.replaces)
	}
	rows, _ := db.All()
	if len(rows) != 1 || rows[0].LastSeen.Unix() != now.Unix() {
		t.Fatalf("renewal must store the exact last-seen: %v", rows)
	}

	// a clean shutdown writes the exact time even though no renewal was due
	*now = now.Add(time.Minute)
	d.Handle(ev("i", ipA))
	d.Tick(nil)
	if c.replaces != 2 {
		t.Fatalf("unexpected write, replaces=%d", c.replaces)
	}
	d.Flush(nil)
	rows, _ = db.All()
	if c.replaces != 3 || rows[0].LastSeen.Unix() != now.Unix() {
		t.Fatalf("Flush must persist exact last-seen: replaces=%d %v", c.replaces, rows)
	}

	// in-memory expiry is measured from the exact last event
	*now = now.Add(24*time.Hour + time.Minute)
	d.Tick(nil)
	if len(d.Snapshot()) != 0 {
		t.Fatal("rule should have expired")
	}
}
