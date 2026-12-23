package main

import (
	"fmt"
	"net"
	"net/netip"
	"sort"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

var families = [2]int{unix.AF_INET, unix.AF_INET6}

func localRoutes(t *Topology, c Config) error {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return snapshotReadError{err}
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
	plan, err := readRoutePlan(c, t, remove, netlink.RuleList, func(f int) ([]netlink.Route, error) {
		return netlink.RouteListFiltered(f, &netlink.Route{Table: unix.RT_TABLE_UNSPEC}, netlink.RT_FILTER_TABLE)
	})
	if err != nil {
		return err
	}
	for _, change := range plan {
		if err := change(); err != nil {
			return err
		}
	}
	return nil
}

// Stage both address families' changes before the first mutation. A dump
// interrupted in the second family must not be mistaken for a read-only
// error if the first family is already known to have drifted.
func readRoutePlan(c Config, t Topology, remove bool, getRules func(int) ([]netlink.Rule, error), getRoutes func(int) ([]netlink.Route, error)) ([]func() error, error) {
	var plan []func() error
	knownDrift := false
	readFailure := func(e error) error {
		if knownDrift || len(plan) != 0 {
			return fmt.Errorf("route snapshot incomplete with known drift: %w", e)
		}
		return snapshotReadError{e}
	}
	for fi, f := range families {
		if fi == 1 && !c.IPv6 && !remove {
			continue
		}
		rules, e := getRules(f)
		if e != nil {
			return nil, readFailure(e)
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
					plan = append(plan, func() error { return netlink.RuleDel(&r) })
				} else {
					have[id] = true
				}
			} else if !remove && len(want) > 0 && (id >= 0 && id <= maxLinks || r.Table > routeBase && r.Table <= routeBase+maxLinks) {
				return nil, fmt.Errorf("policy rule conflict at priority %d", r.Priority)
			}
		}
		if len(want) > 0 && !have[0] {
			knownDrift = true
		}
		for id := range want {
			if !have[id] {
				knownDrift = true
				break
			}
		}
		list, e := getRoutes(f)
		if e != nil {
			return nil, readFailure(e)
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
					return nil, fmt.Errorf("routing table %d in use", r.Table)
				}
				continue
			}
			if ok && r.LinkIndex == w.LinkIndex && r.Gw.Equal(w.Gw) && r.MTU == w.MTU {
				matched[id] = true
				continue
			}
			plan = append(plan, func() error { return netlink.RouteDel(&r) })
		}
		if len(want) > 0 && !have[0] {
			plan = append(plan, func() error { return netlink.RuleAdd(rule(f, 0, true)) })
		}
		for id, r := range want {
			if !matched[id] {
				plan = append(plan, func() error { return netlink.RouteAdd(&r) })
			}
			if !have[id] {
				plan = append(plan, func() error { return netlink.RuleAdd(rule(f, id, false)) })
			}
		}
	}
	return plan, nil
}
