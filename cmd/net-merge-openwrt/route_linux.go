package main

import (
	"fmt"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
	"net"
	"net/netip"
	"sort"
)

var families = [2]int{unix.AF_INET, unix.AF_INET6}

func localRoutes(t *Topology, c Config) error {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, a := range addrs {
		p, e := netip.ParsePrefix(a.String())
		if e != nil || p.Bits() == 0 {
			continue
		}
		f := 0
		if p.Addr().Is6() {
			f = 1
		}
		s := p.Masked().String()
		if !seen[s] {
			t.Local[f] = append(t.Local[f], s)
			seen[s] = true
		}
	}
	for f := range t.Local {
		sort.Strings(t.Local[f])
	}
	target, _ := netip.ParseAddrPort(c.Probe)
	if routes, e := netlink.RouteGet(net.IP(target.Addr().AsSlice())); e == nil && len(routes) > 0 {
		t.Default = routes[0].LinkIndex
	}
	return nil
}

func rule(f, id int, main bool) *netlink.Rule {
	r := netlink.NewRule()
	r.Family = f
	r.Protocol = protocol
	r.Priority = routeBase + id
	r.Table = routeBase + id
	r.Mark = tag + uint32(id)
	if main {
		r.Priority = routeBase
		r.Table = unix.RT_TABLE_MAIN
		r.Mark = tag
		mask := uint32(reservedMask)
		r.Mask = &mask
		r.SuppressPrefixlen = 0 // specific routes, VPN and management networks win
	}
	return r
}
func ours(r netlink.Rule) bool {
	id := r.Priority - routeBase
	if id < 0 || id > maxLinks || r.Protocol != protocol {
		return false
	}
	want := rule(r.Family, id, id == 0)
	mask := uint32(0xffffffff)
	if r.Mask != nil {
		mask = *r.Mask
	}
	return r.Table == want.Table && r.Mark == want.Mark && ((id == 0 && mask == reservedMask && r.SuppressPrefixlen == 0) || (id > 0 && mask == 0xffffffff))
}
func tableRoute(f int, p Path, table, mtu int) netlink.Route {
	dst := "0.0.0.0/0"
	if f == unix.AF_INET6 {
		dst = "::/0"
	}
	_, n, _ := net.ParseCIDR(dst)
	r := netlink.Route{Family: f, Table: table, LinkIndex: p.Index, Protocol: protocol, Dst: n, MTU: mtu, Scope: netlink.SCOPE_LINK}
	if p.GW != "" {
		r.Gw = net.ParseIP(p.GW)
		r.Flags = unix.RTNH_F_ONLINK
		r.Scope = netlink.SCOPE_UNIVERSE
	}
	return r
}

// Never replace foreign routes. Reconciliation is separate from health and
// weight changes, so a probe failure cannot tear down existing paths.
func routes(c Config, t Topology, remove bool) error {
	for fi, f := range families {
		if fi == 1 && !c.IPv6 && !remove {
			continue
		}
		rules, e := netlink.RuleList(f)
		if e != nil {
			return e
		}
		have := map[int]bool{}
		want := map[int]netlink.Route{}
		if !remove {
			for _, l := range t.Links {
				if p := l.Paths[fi]; p.Index != 0 {
					want[l.ID] = tableRoute(f, p, l.table(), c.MTU)
				}
			}
		}
		for _, r := range rules {
			id := r.Priority - routeBase
			if ours(r) {
				if _, ok := want[id]; !ok && !(id == 0 && len(want) > 0) {
					if e = netlink.RuleDel(&r); e != nil {
						return e
					}
				} else {
					have[id] = true
				}
			} else if !remove && len(want) > 0 && (id >= 0 && id <= maxLinks || r.Table > routeBase && r.Table <= routeBase+maxLinks) {
				return fmt.Errorf("policy rule conflict at priority %d", r.Priority)
			}
		}
		list, e := netlink.RouteListFiltered(f, &netlink.Route{Table: unix.RT_TABLE_UNSPEC}, netlink.RT_FILTER_TABLE)
		if e != nil {
			return e
		}
		matched := map[int]bool{}
		for _, r := range list {
			id := r.Table - routeBase
			if id <= 0 || id > maxLinks {
				continue
			}
			w, ok := want[id]
			bits := 0
			if r.Dst != nil {
				bits, _ = r.Dst.Mask.Size()
			}
			if r.Protocol != protocol || bits != 0 {
				if ok {
					return fmt.Errorf("routing table %d in use", r.Table)
				}
				continue
			}
			if ok && r.LinkIndex == w.LinkIndex && r.Gw.Equal(w.Gw) && r.MTU == w.MTU {
				matched[id] = true
				continue
			}
			if e = netlink.RouteDel(&r); e != nil {
				return e
			}
		}
		if len(want) > 0 && !have[0] {
			if e = netlink.RuleAdd(rule(f, 0, true)); e != nil {
				return e
			}
		}
		for id, r := range want {
			if !matched[id] {
				if e = netlink.RouteAdd(&r); e != nil {
					return e
				}
			}
			if !have[id] {
				if e = netlink.RuleAdd(rule(f, id, false)); e != nil {
					return e
				}
			}
		}
	}
	return nil
}
