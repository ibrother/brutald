package logparse

import (
	"net/netip"
	"time"
)

// ConnTable maps connection ID -> client address with bounded memory.
// Two generations are rotated, so an entry lives between maxAge and 2*maxAge.
// Not safe for concurrent use (only the tailer goroutine touches it).
type ConnTable struct {
	cur, prev map[uint64]netip.Addr
	rotatedAt time.Time
	maxAge    time.Duration
	maxLen    int
}

func NewConnTable(maxAge time.Duration, maxLen int) *ConnTable {
	return &ConnTable{
		cur:       make(map[uint64]netip.Addr),
		rotatedAt: time.Now(),
		maxAge:    maxAge,
		maxLen:    maxLen,
	}
}

func (t *ConnTable) Put(id uint64, a netip.Addr) {
	if len(t.cur) >= t.maxLen || time.Since(t.rotatedAt) > t.maxAge {
		t.prev, t.cur = t.cur, make(map[uint64]netip.Addr)
		t.rotatedAt = time.Now()
	}
	t.cur[id] = a
}

func (t *ConnTable) Get(id uint64) (netip.Addr, bool) {
	if a, ok := t.cur[id]; ok {
		return a, true
	}
	a, ok := t.prev[id]
	return a, ok
}
