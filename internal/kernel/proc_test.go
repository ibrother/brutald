package kernel

import (
	"bufio"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseRules(t *testing.T) {
	in := "dst=203.0.113.5/32 rate=12500000 gain=20 lock=1 id=1 members=3 sent=1834021376\n" +
		"dst=2001:db8::1/128 rate=37500000 gain=20 lock=1 id=2 members=0 sent=0\n\n"
	rs, err := ParseRules(bufio.NewScanner(strings.NewReader(in)))
	if err != nil || len(rs) != 2 {
		t.Fatalf("%v %v", rs, err)
	}
	if rs[0].Prefix != netip.MustParsePrefix("203.0.113.5/32") || rs[0].Rate != 12500000 {
		t.Errorf("bad rule 0: %+v", rs[0])
	}
	if rs[1].Prefix != netip.MustParsePrefix("2001:db8::1/128") || rs[1].Rate != 37500000 {
		t.Errorf("bad rule 1: %+v", rs[1])
	}
	if _, err := ParseRules(bufio.NewScanner(strings.NewReader("garbage\n"))); err == nil {
		t.Error("expected error on garbage")
	}
}

func TestProcWriteFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules")
	os.WriteFile(path, nil, 0o600)
	p := &Proc{Path: path, Lock: true}
	if err := p.Add(Rule{netip.MustParsePrefix("1.2.3.4/32"), 12500000}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if string(b) != "add 1.2.3.4/32 rate=12500000" {
		t.Fatalf("got %q", b)
	}
	os.WriteFile(path, nil, 0o600)
	p = &Proc{Path: path, Gain: 25}
	p.Add(Rule{netip.MustParsePrefix("2001:db8::1/128"), 1250000})
	b, _ = os.ReadFile(path)
	if string(b) != "add 2001:db8::1/128 rate=1250000 gain=25 nolock" {
		t.Fatalf("got %q", b)
	}
	os.WriteFile(path, nil, 0o600)
	p.Del(netip.MustParsePrefix("1.2.3.4/32"))
	b, _ = os.ReadFile(path)
	if string(b) != "del 1.2.3.4/32" {
		t.Fatalf("got %q", b)
	}
}

func TestMissingProcFileIsAnError(t *testing.T) {
	// no proc file = module not loaded; must not be mistaken for "rule already gone"
	p := &Proc{Path: filepath.Join(t.TempDir(), "nope")}
	if err := p.Del(netip.MustParsePrefix("1.2.3.4/32")); err == nil {
		t.Fatal("expected an error when the rules file does not exist")
	}
}
