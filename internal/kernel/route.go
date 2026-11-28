package kernel

import (
	"errors"
	"fmt"
	"net"
	"net/netip"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

// RouteProto is the routing protocol id brutalctl uses, so both tools recognise
// each other's routes.
const RouteProto = 233

// Routes manages `congctl [lock] <algo>` host routes through netlink (no `ip` binary).
type Routes struct {
	Algo string // congestion control algorithm; "" means "brutal"
	Lock bool
}

func (r *Routes) algo() string {
	if r.Algo == "" {
		return "brutal"
	}
	return r.Algo
}

func ipNet(p netip.Prefix) *net.IPNet {
	a := p.Addr()
	return &net.IPNet{IP: net.IP(a.AsSlice()), Mask: net.CIDRMask(p.Bits(), a.BitLen())}
}

func family(p netip.Prefix) int {
	if p.Addr().Is6() {
		return unix.AF_INET6
	}
	return unix.AF_INET
}

// Ensure installs/refreshes the route for p. Next hop and device are copied from
// the route the kernel currently selects for that address (normally the default route).
func (r *Routes) Ensure(p netip.Prefix) error {
	addr := p.Addr()
	rts, err := netlink.RouteGet(net.IP(addr.AsSlice()))
	if err != nil {
		return fmt.Errorf("route get %s: %w", addr, err)
	}
	// Prefer a result that is not already one of ours, so a refresh keeps the
	// original next hop; any result carries the same gw/dev anyway.
	var gw net.IP
	oif := 0
	for _, rt := range rts {
		if rt.Type == unix.RTN_LOCAL {
			return nil // our own address; nothing to do
		}
		if rt.LinkIndex != 0 {
			gw, oif = rt.Gw, rt.LinkIndex
			break
		}
	}
	if oif == 0 {
		return fmt.Errorf("no output device for %s", addr)
	}
	return r.replace(p, gw, oif)
}

func (r *Routes) replace(p netip.Prefix, gw net.IP, oif int) error {
	req := nl.NewNetlinkRequest(unix.RTM_NEWROUTE, unix.NLM_F_CREATE|unix.NLM_F_REPLACE|unix.NLM_F_ACK)

	msg := nl.NewRtMsg()
	msg.Family = uint8(family(p))
	msg.Dst_len = uint8(p.Bits())
	msg.Protocol = RouteProto
	msg.Scope = unix.RT_SCOPE_LINK
	if len(gw) > 0 {
		msg.Scope = unix.RT_SCOPE_UNIVERSE
	}
	req.AddData(msg)

	req.AddData(nl.NewRtAttr(unix.RTA_DST, p.Addr().AsSlice()))
	if len(gw) > 0 {
		if p.Addr().Is4() {
			gw = gw.To4()
		}
		req.AddData(nl.NewRtAttr(unix.RTA_GATEWAY, gw))
	}
	req.AddData(nl.NewRtAttr(unix.RTA_OIF, nl.Uint32Attr(uint32(oif))))

	// RTA_METRICS { RTAX_CC_ALGO = "<algo>", [RTAX_LOCK = 1<<RTAX_CC_ALGO] }
	// This is exactly what `ip route ... congctl lock <algo>` sends.
	metrics := nl.NewRtAttr(unix.RTA_METRICS, nil)
	metrics.AddChild(nl.NewRtAttr(unix.RTAX_CC_ALGO, nl.ZeroTerminated(r.algo())))
	if r.Lock {
		metrics.AddChild(nl.NewRtAttr(unix.RTAX_LOCK, nl.Uint32Attr(1<<unix.RTAX_CC_ALGO)))
	}
	req.AddData(metrics)

	_, err := req.Execute(unix.NETLINK_ROUTE, 0)
	if err != nil {
		return fmt.Errorf("route replace %s: %w", p, err)
	}
	return nil
}

// Remove deletes the route; a missing route is not an error.
func (r *Routes) Remove(p netip.Prefix) error {
	err := netlink.RouteDel(&netlink.Route{Dst: ipNet(p), Protocol: RouteProto})
	if err != nil && !errors.Is(err, unix.ESRCH) {
		return fmt.Errorf("route del %s: %w", p, err)
	}
	return nil
}

// List returns all proto-233 destination prefixes (both families, main table).
func (r *Routes) List() (map[netip.Prefix]struct{}, error) {
	rts, err := netlink.RouteListFiltered(netlink.FAMILY_ALL,
		&netlink.Route{Protocol: RouteProto}, netlink.RT_FILTER_PROTOCOL)
	if err != nil {
		return nil, fmt.Errorf("route list: %w", err)
	}
	res := make(map[netip.Prefix]struct{}, len(rts))
	for _, rt := range rts {
		if rt.Dst == nil {
			continue
		}
		a, ok := netip.AddrFromSlice(rt.Dst.IP)
		if !ok {
			continue
		}
		ones, _ := rt.Dst.Mask.Size()
		res[netip.PrefixFrom(a.Unmap(), ones)] = struct{}{}
	}
	return res, nil
}
