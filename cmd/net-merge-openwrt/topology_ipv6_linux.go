package main

import (
	"net"
	"net/netip"
	"slices"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

var globalUnicast6 = netip.MustParsePrefix("2000::/3") // same scope as the nft steering rules
func global6(a netip.Addr) bool                        { return a.Zone() == "" && globalUnicast6.Contains(a) }
func (a Address) valid() bool                          { return a.Valid == nil || *a.Valid > 0 }
func (a Address) preferred() bool                      { return a.Preferred == nil || *a.Preferred > 0 }
func (a Address) prefix() (netip.Prefix, bool) {
	ip, err := netip.ParseAddr(a.Address)
	if err != nil || !global6(ip) || a.Mask < 16 || a.Mask > 128 {
		return netip.Prefix{}, false
	}
	return netip.PrefixFrom(ip, a.Mask).Masked(), true
}

// Linux source addresses, grouped by the configured netifd LAN names.
// Never guess "::1", enable non-local binding, or pick a sibling uplink's
// address. A missing/incomplete kernel snapshot disables only PD fallback.
func readPDLocals(lans map[string]string) map[string][]netip.Addr {
	out := make(map[string][]netip.Addr)
	if len(lans) == 0 {
		return out
	}
	addrs, err := netlink.AddrList(nil, unix.AF_INET6)
	if err != nil {
		return out
	}
	for name, device := range lans {
		iface, err := net.InterfaceByName(device)
		if err != nil || iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		for _, addr := range addrs {
			if addr.LinkIndex != iface.Index || addr.IPNet == nil || addr.Flags&(unix.IFA_F_TENTATIVE|unix.IFA_F_DADFAILED|unix.IFA_F_DEPRECATED) != 0 {
				continue
			}
			ip, ok := netip.AddrFromSlice(addr.IP)
			if ok && global6(ip) {
				out[name] = append(out[name], ip)
			}
		}
	}
	return out
}

// Both hierarchy checks matter: delegation from THIS WAN and the actual
// subnet netifd assigned from it to this LAN. Reordering input has no effect.
func selectPDSource(delegations []delegatedPrefix, locals map[string][]netip.Addr, usable func(netip.Addr) bool) netip.Addr {
	var best netip.Addr
	for _, pd := range delegations {
		prefix, ok := pd.Address.prefix()
		if !ok || !pd.valid() || !pd.preferred() {
			continue
		}
		for name, sub := range pd.Assigned {
			p, ok := sub.prefix()
			if !ok || p.Bits() < prefix.Bits() || !prefix.Contains(p.Addr()) {
				continue
			}
			for _, ip := range locals[name] {
				if global6(ip) && p.Contains(ip) && (!best.IsValid() || ip.Compare(best) < 0) && usable(ip) {
					best = ip
				}
			}
		}
	}
	return best
}

// Deterministic and non-overlapping even when the WAN GUA is part of its PD.
func canonicalSources(prefixes []netip.Prefix) []string {
	slices.SortFunc(prefixes, func(a, b netip.Prefix) int {
		if n := a.Addr().Compare(b.Addr()); n != 0 {
			return n
		}
		return a.Bits() - b.Bits()
	})
	var out []string
	var last netip.Prefix
	for _, p := range prefixes {
		if last.IsValid() && last.Contains(p.Addr()) {
			continue
		}
		out = append(out, p.String())
		last = p
	}
	return out
}
