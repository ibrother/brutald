// Package daemon holds brutald's state machine: log events -> rules, expiry, and
// reconciliation between kernel, memory and the SQLite store.
package daemon

import (
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"brutald/internal/config"
	"brutald/internal/kernel"
	"brutald/internal/logparse"
	"brutald/internal/store"
)

// Rules is the kernel rule interface (implemented by kernel.Proc).
type Rules interface {
	Add(kernel.Rule) error
	Del(netip.Prefix) error
	Read() ([]kernel.Rule, error)
}

// Router manages the congctl routes (implemented by kernel.Routes).
type Router interface {
	Ensure(netip.Prefix) error
	Remove(netip.Prefix) error
	List() (map[netip.Prefix]struct{}, error)
}

// Persister is implemented by store.Store.
type Persister interface {
	All() ([]store.Row, error)
	Replace([]store.Row) error
	Save([]store.Row, []netip.Prefix, map[string]string) error
}

// restoredUser is the pseudo user that carries a rate which was restored from the
// database or adopted from the kernel (we do not know which real users it came from).
const restoredUser = "\x00restored"

type userEnt struct {
	rate uint64
	seen time.Time
}

type ent struct {
	rate   uint64
	seen   time.Time // exact last authenticated activity (in memory)
	saved  time.Time // value of seen last written to the database
	renew  bool      // a connection arrived while the on-disk lifetime was <= renew_before
	pinned bool      // non host-length rule installed by someone else: never expire
	users  map[string]userEnt
}

type Daemon struct {
	cfg    *config.Config
	rules  Rules
	routes Router // nil when manage_route = false
	db     Persister
	log    *slog.Logger
	now    func() time.Time

	mu           sync.Mutex
	tbl          map[netip.Prefix]*ent
	dirty        bool
	lastRouteChk time.Time
}

func New(cfg *config.Config, r Rules, rt Router, db Persister, log *slog.Logger) *Daemon {
	return &Daemon{cfg: cfg, rules: r, routes: rt, db: db, log: log, now: time.Now,
		tbl: make(map[netip.Prefix]*ent)}
}

func hostPrefix(a netip.Addr) netip.Prefix { return netip.PrefixFrom(a, a.BitLen()) }

func isHost(p netip.Prefix) bool { return p.Bits() == p.Addr().BitLen() }

func usable(a netip.Addr) bool {
	return a.IsValid() && !a.IsLoopback() && !a.IsUnspecified() && !a.IsMulticast() &&
		!a.IsLinkLocalUnicast() && !a.IsLinkLocalMulticast()
}

// Load reads the database into memory (expired host rules are dropped).
func (d *Daemon) Load() error {
	rows, err := d.db.All()
	if err != nil {
		return err
	}
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range rows {
		if !r.Pinned && now.Sub(r.LastSeen) > d.cfg.TTL.D() {
			d.dirty = true
			continue
		}
		d.tbl[r.Prefix] = &ent{rate: r.Rate, seen: r.LastSeen, saved: r.LastSeen, pinned: r.Pinned,
			users: map[string]userEnt{restoredUser: {r.Rate, r.LastSeen}}}
	}
	return nil
}

// Handle processes an authenticated (user, client address) observation.
func (d *Daemon) Handle(ev logparse.Event, addr netip.Addr) {
	if ev.Kind != logparse.KindUser || !usable(addr) {
		return
	}
	now := d.now()
	seen := ev.Time
	if seen.IsZero() || seen.After(now) {
		seen = now
	}
	if now.Sub(seen) > d.cfg.TTL.D() {
		return // replayed history older than the TTL
	}
	rate := d.cfg.RateBps(ev.User)
	p := hostPrefix(addr)

	d.mu.Lock()
	defer d.mu.Unlock()
	e := d.tbl[p]
	isNew := e == nil
	if isNew {
		e = &ent{users: make(map[string]userEnt, 1)}
	}
	if u, ok := e.users[ev.User]; !ok || seen.After(u.seen) || u.rate != rate {
		e.users[ev.User] = userEnt{rate, maxTime(seen, u.seen)}
	}
	if seen.After(e.seen) {
		e.seen = seen // exact in memory; written to disk lazily, see persist()
	}
	if !e.pinned && seen.After(e.saved) && e.saved.Add(d.cfg.TTL.D()).Sub(now) <= d.cfg.RenewBefore.D() {
		e.renew = true // on-disk expiry is close and the IP is still active: renew it
	}
	newRate := maxRate(e)
	if isNew || newRate != e.rate {
		old := e.rate
		e.rate = newRate
		if err := d.apply(p, e); err != nil {
			d.log.Error("apply rule failed", "prefix", p, "rate", newRate, "err", err)
			if isNew {
				return // do not remember what the kernel does not have; next event retries
			}
			e.rate = old
			return
		}
		d.log.Info("rule set", "prefix", p, "user", ev.User, "mbps", float64(newRate)/125000)
		d.dirty = true
	}
	if isNew {
		d.tbl[p] = e
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func maxRate(e *ent) uint64 {
	var m uint64
	for _, u := range e.users {
		if u.rate > m {
			m = u.rate
		}
	}
	return m
}

// apply writes the rule and (optionally) route to the kernel. d.mu must be held.
func (d *Daemon) apply(p netip.Prefix, e *ent) error {
	if err := d.rules.Add(kernel.Rule{Prefix: p, Rate: e.rate}); err != nil {
		return err
	}
	if d.routes != nil {
		if err := d.routes.Ensure(p); err != nil {
			d.log.Warn("route install failed (rule is set)", "prefix", p, "err", err)
		}
	}
	return nil
}

// remove deletes the rule, then the route. It reports only the rule error: if the
// rule is still in the kernel we must keep our entry (and retry), otherwise the next
// reconcile would adopt the leftover rule as new and give it a fresh TTL. A route that
// could not be removed is harmless and gets cleaned by reconcileRoutes.
func (d *Daemon) remove(p netip.Prefix) error {
	if err := d.rules.Del(p); err != nil {
		return err
	}
	if d.routes != nil {
		if err := d.routes.Remove(p); err != nil {
			d.log.Warn("route delete failed", "prefix", p, "err", err)
		}
	}
	return nil
}

// Tick runs reconciliation, expiry and (throttled) persistence. Safe to call periodically.
func (d *Daemon) Tick(meta map[string]string) { d.tick(meta, false) }

// Flush is Tick that always writes the exact last-seen times; call it on shutdown.
func (d *Daemon) Flush(meta map[string]string) { d.tick(meta, true) }

func (d *Daemon) tick(meta map[string]string, force bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	d.reconcile(now)
	d.sweep(now)
	d.persist(meta, force)
}

// reconcile: kernel wins when it has rules; when it is empty, our table is restored.
func (d *Daemon) reconcile(now time.Time) {
	kr, err := d.rules.Read()
	if err != nil {
		d.log.Warn("cannot read kernel rules (module not loaded?)", "err", err)
		return
	}
	if len(kr) == 0 {
		if len(d.tbl) > 0 {
			d.log.Info("kernel has no rules, restoring from database", "count", len(d.tbl))
			for p, e := range d.tbl {
				if err := d.apply(p, e); err != nil {
					d.log.Error("restore rule failed", "prefix", p, "err", err)
				}
			}
		}
		d.reconcileRoutes(now, true)
		return
	}

	km := make(map[netip.Prefix]uint64, len(kr))
	for _, r := range kr {
		km[r.Prefix] = r.Rate
	}
	same := len(km) == len(d.tbl)
	if same {
		for p, e := range d.tbl {
			if r, ok := km[p]; !ok || r != e.rate {
				same = false
				break
			}
		}
	}
	if !same {
		d.log.Warn("kernel rules differ from local state, adopting kernel state",
			"kernel", len(km), "local", len(d.tbl))
		nt := make(map[netip.Prefix]*ent, len(km))
		for p, rate := range km {
			if old := d.tbl[p]; old != nil {
				if old.rate != rate {
					old.rate = rate
					old.users = map[string]userEnt{restoredUser: {rate, old.seen}}
				}
				nt[p] = old
				continue
			}
			nt[p] = &ent{rate: rate, seen: now, pinned: !isHost(p),
				users: map[string]userEnt{restoredUser: {rate, now}}}
		}
		d.tbl = nt
		d.dirty = true
	}
	d.reconcileRoutes(now, !same)
}

// reconcileRoutes makes sure every rule has a route and no stale proto-233 route
// remains. Costs two forks of `ip`, so it only runs on changes or every 10 minutes.
func (d *Daemon) reconcileRoutes(now time.Time, force bool) {
	if d.routes == nil {
		return
	}
	if !force && now.Sub(d.lastRouteChk) < 10*time.Minute {
		return
	}
	d.lastRouteChk = now
	have, err := d.routes.List()
	if err != nil {
		d.log.Warn("list routes failed", "err", err)
		return
	}
	for p := range d.tbl {
		if _, ok := have[p]; !ok {
			if err := d.routes.Ensure(p); err != nil {
				d.log.Warn("route install failed", "prefix", p, "err", err)
			}
		}
	}
	for p := range have {
		if _, ok := d.tbl[p]; !ok {
			if err := d.routes.Remove(p); err != nil {
				d.log.Warn("stale route delete failed", "prefix", p, "err", err)
			}
		}
	}
}

// sweep expires users/IPs and lowers rates when a high-rate user is gone.
func (d *Daemon) sweep(now time.Time) {
	ttl := d.cfg.TTL.D()
	for p, e := range d.tbl {
		if e.pinned {
			continue
		}
		for name, u := range e.users {
			if now.Sub(u.seen) > ttl {
				delete(e.users, name)
			}
		}
		if len(e.users) == 0 {
			if err := d.remove(p); err != nil {
				d.log.Warn("expired rule not deleted, will retry", "prefix", p, "err", err)
				continue
			}
			delete(d.tbl, p)
			d.dirty = true
			d.log.Info("rule expired", "prefix", p)
			continue
		}
		if r := maxRate(e); r != e.rate {
			e.rate = r
			if err := d.apply(p, e); err != nil {
				d.log.Error("rate update failed", "prefix", p, "err", err)
			} else {
				d.dirty = true
			}
		}
	}
}

// persist writes the table when it changed structurally (rule added/removed, rate
// changed, kernel state adopted), when an IP got a connection while its on-disk expiry
// had <= renew_before left (see Handle), or on force. Everything else is memory only:
// with ttl=24h and renew_before=1h a permanently busy IP is written about once a day and
// an idle IP never. Expiry itself always uses the exact in-memory time. The only cost of
// the lazy copy shows after a crash (a clean shutdown calls Flush): the restarted daemon
// may expire an IP early, and that IP's next connection simply re-creates the rule.
func (d *Daemon) persist(meta map[string]string, force bool) {
	write := d.dirty
	for _, e := range d.tbl {
		if e.renew || (force && !e.pinned && e.seen.After(e.saved)) {
			write = true
			break
		}
	}
	if write {
		rows := make([]store.Row, 0, len(d.tbl))
		for p, e := range d.tbl {
			rows = append(rows, store.Row{Prefix: p, Rate: e.rate, LastSeen: e.seen, Pinned: e.pinned})
		}
		if err := d.db.Replace(rows); err != nil {
			d.log.Error("persist failed", "err", err)
			return
		}
		for _, e := range d.tbl {
			e.saved, e.renew = e.seen, false
		}
		d.dirty = false
	}
	if meta != nil {
		if err := d.db.Save(nil, nil, meta); err != nil {
			d.log.Error("persist meta failed", "err", err)
		}
	}
}

// Snapshot is used by tests and diagnostics.
func (d *Daemon) Snapshot() map[netip.Prefix]uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	m := make(map[netip.Prefix]uint64, len(d.tbl))
	for p, e := range d.tbl {
		m[p] = e.rate
	}
	return m
}
