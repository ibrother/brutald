package kernel

import (
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/vishvananda/netlink"
)

// TestRoutesInNetns runs against the real kernel inside a private network namespace:
//
//	unshare -rn env BRUTALD_NETNS_TEST=1 go test ./internal/kernel -run Netns -v
//
// It uses "reno" instead of "brutal" because the brutal module is not loaded in CI.
func TestRoutesInNetns(t *testing.T) {
	if os.Getenv("BRUTALD_NETNS_TEST") == "" {
		t.Skip("set BRUTALD_NETNS_TEST=1 inside `unshare -rn`")
	}
	la := netlink.NewLinkAttrs()
	la.Name = "dum0"
	if err := netlink.LinkAdd(&netlink.Dummy{LinkAttrs: la}); err != nil {
		t.Skipf("cannot create dummy link: %v", err)
	}
	l, _ := netlink.LinkByName("dum0")
	netlink.LinkSetUp(l)
	a, _ := netlink.ParseAddr("192.0.2.2/24")
	if err := netlink.AddrAdd(l, a); err != nil {
		t.Fatal(err)
	}
	a6, _ := netlink.ParseAddr("2001:db8::2/64")
	netlink.AddrAdd(l, a6)
	if err := netlink.RouteAdd(&netlink.Route{Gw: net.ParseIP("192.0.2.1"), LinkIndex: l.Attrs().Index}); err != nil {
		t.Fatal(err)
	}

	r := &Routes{Algo: "reno", Lock: true}
	p4 := netip.MustParsePrefix("114.97.154.240/32")
	if err := r.Ensure(p4); err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("ip", "route", "show", "proto", "233").CombinedOutput()
	s := string(out)
	t.Logf("kernel route: %s", strings.TrimSpace(s))
	for _, want := range []string{"114.97.154.240", "via 192.0.2.1", "dev dum0", "congctl lock reno"} {
		if !strings.Contains(s, want) {
			t.Errorf("route missing %q in %q", want, s)
		}
	}

	// idempotent refresh + unlocked variant
	r.Lock = false
	if err := r.Ensure(p4); err != nil {
		t.Fatal(err)
	}
	out, _ = exec.Command("ip", "route", "show", "proto", "233").CombinedOutput()
	if strings.Contains(string(out), "lock") || !strings.Contains(string(out), "congctl reno") {
		t.Errorf("unlocked route wrong: %s", out)
	}

	p6 := netip.MustParsePrefix("2001:db8:1::1/128")
	if err := r.Ensure(p6); err != nil {
		t.Logf("ipv6 ensure: %v (no v6 default route in this ns)", err)
	}

	m, err := r.List()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m[p4]; !ok {
		t.Fatalf("List missing %s: %v", p4, m)
	}
	if err := r.Remove(p4); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove(p4); err != nil {
		t.Fatalf("removing a missing route must not fail: %v", err)
	}
	m, _ = r.List()
	if _, ok := m[p4]; ok {
		t.Fatal("route still present after Remove")
	}
}
