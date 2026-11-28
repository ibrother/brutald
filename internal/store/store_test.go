package store

import (
	"net/netip"
	"path/filepath"
	"testing"
	"time"
)

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	rows := []Row{
		{netip.MustParsePrefix("1.2.3.4/32"), 12500000, time.Unix(1700000000, 0), false},
		{netip.MustParsePrefix("2001:db8::1/128"), 37500000, time.Unix(1700000100, 0), false},
		{netip.MustParsePrefix("203.0.113.0/24"), 1250000, time.Unix(1700000200, 0), true},
	}
	if err := s.Replace(rows); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(nil, []netip.Prefix{rows[0].Prefix}, map[string]string{"tail_inode": "55", "tail_off": "1234"}); err != nil {
		t.Fatal(err)
	}

	// readable by another handle at any time (dump while the daemon runs)
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := ro.All(); len(r) != 2 {
		t.Fatalf("read-only view sees %v", r)
	}
	s.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, _ := s.All()
	if len(got) != 2 {
		t.Fatalf("want 2 rows, got %v", got)
	}
	m := map[netip.Prefix]Row{}
	for _, r := range got {
		m[r.Prefix] = r
	}
	if r := m[rows[1].Prefix]; r.Rate != 37500000 || r.LastSeen.Unix() != 1700000100 || r.Pinned {
		t.Errorf("bad v6 row %+v", r)
	}
	if r := m[rows[2].Prefix]; !r.Pinned {
		t.Errorf("pinned lost %+v", r)
	}
	if ino, off := s.TailPos(); ino != 55 || off != 1234 {
		t.Errorf("tail pos %d %d", ino, off)
	}
}
