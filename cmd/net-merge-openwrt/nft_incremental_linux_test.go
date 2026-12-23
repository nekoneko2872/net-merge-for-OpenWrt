package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func incrementalCase() (Config, Topology) {
	c := Config{IPv6: true, Failover: true, Manual: true, UDPMax: 16, UDPTimeout: 30}
	t := Topology{Links: []*Link{
		{Policy: Policy{ID: 1, Weight: 1, Limit: [2]float64{100_000, 0}}, Health: [2]Health{{Live: true}, {Live: true}}, Paths: [2]Path{{Index: 2, Dev: "wan1"}, {Index: 2, Dev: "wan1", Sources: []string{"2001:db8:1::/64"}}}},
		{Policy: Policy{ID: 2, Weight: 1}, Health: [2]Health{{Live: true}, {Live: true}}, Paths: [2]Path{{Index: 3, Dev: "wan2"}, {Index: 3, Dev: "wan2", Sources: []string{"2001:db8:2::/64"}}}},
	}, LAN: []string{"br-lan"}, Local: [2][]string{{"192.168.1.0/24"}, {"2001:db8::/64"}}}
	return c, t
}
func TestNFTIncrementalFailoverAndUDPGate(t *testing.T) {
	c, top := incrementalCase()
	var fw Firewall
	var script string
	capture := func(s string) error { script = s; return nil }
	if err := fw.install(c, top, "", choices(c, top), capture); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "limit rate over") || !strings.Contains(script, "route4 { 0x4e4d0001, 0x4e4d0002 }") {
		t.Fatal(script)
	}
	start := fw.last
	top.Links[0].Health = [2]Health{}
	top.Links[1].UDP = 16
	// These conditions must not reset table-wide connlimit or limit tokens.
	if !fw.base.matches(c, top) {
		t.Fatal("runtime change incorrectly counted as static")
	}
	if err := fw.refresh(choices(c, top), livePolicyFor(c, top), start.Add(4*time.Second), capture); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"route4 { 0x4e4d0002 }", "route6 { 0x4e4d0002 }", "blocked_l4 { udp }", "flush chain inet net_merge select4", "flush chain inet net_merge select6", "2001:db8:2::/64"} {
		if !strings.Contains(script, s) {
			t.Fatal(s, script)
		}
	}
	for _, s := range []string{"table inet net_merge {", "alive", "limit rate", "ct count", "2001:db8:1::/64", "0x4e4d0001"} {
		if strings.Contains(script, s) {
			t.Fatal(s, script)
		}
	}
	if fw.last != start {
		t.Fatal("unrelated set update postponed heartbeat")
	}
	n := 0
	count := func(s string) error { n++; script = s; return nil }
	if err := fw.refresh(fw.pick, fw.live, start.Add(5*time.Second), count); err != nil || n != 0 {
		t.Fatal(err, n)
	}
	if err := fw.refresh(fw.pick, fw.live, start.Add(9*time.Second), count); err != nil || n != 1 || script != "flush set inet net_merge alive\nadd element inet net_merge alive { ipv4, ipv6 }\n" {
		t.Fatal(err, n, script)
	}
	// Reopen gate and remove all marks: an empty set must only be flushed.
	top.Links[1].UDP = 0
	top.Links[1].Health = [2]Health{}
	if err := fw.refresh(choices(c, top), livePolicyFor(c, top), start.Add(11*time.Second), capture); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"flush set inet net_merge route4", "flush set inet net_merge route6", "flush set inet net_merge blocked_l4"} {
		if !strings.Contains(script, s) {
			t.Fatal(s, script)
		}
	}
	if strings.Contains(script, "add element") {
		t.Fatal(script)
	}
}

func TestNFTIncrementalSourcesAndRestore(t *testing.T) {
	c, top := incrementalCase()
	old := livePolicyFor(c, top)
	top.Links[0].Paths[1].Sources = []string{"2001:db8:12::/64"}
	next := livePolicyFor(c, top)
	script := next.delta(old)
	if !strings.HasPrefix(script, "flush chain inet net_merge select6\n") || !strings.Contains(script, "2001:db8:12::/64 } ct mark set 0x4e4d0001 return") || strings.Contains(script, "flush set") {
		t.Fatal(script)
	}
	c.Failover = false
	top.Links[0].Health = [2]Health{}
	if p := livePolicyFor(c, top); p.route != old.route || strings.Contains(p.select6, "2001:db8:12") {
		t.Fatal(p)
	}
	top.Links[0].Paths[1] = Path{}
	if p := livePolicyFor(c, top); strings.Contains(p.route[1], "0x4e4d0001") {
		t.Fatal("missing path restores a mark", p)
	}
	c.IPv6 = false
	if p := livePolicyFor(c, top); p.select6 != "" {
		t.Fatal(p)
	}
}

func TestNFTStaticPolicySnapshotsAndFailure(t *testing.T) {
	c, top := incrementalCase()
	saved := basePolicyFor(c, top)
	if !saved.matches(c, top) {
		t.Fatal("bad snapshot")
	}
	top.Links[0].Paths[1].Sources[0] = "2001:db8:44::/64"
	if !saved.matches(c, top) {
		t.Fatal("source change requires whole table")
	}
	m := membersFor(top)
	top.Local[0][0] = "10.1.0.0/16"
	if !saved.matches(c, top) || m.matches(top) {
		t.Fatal("prefix change must affect membership only")
	}
	top.Local[0][0] = "192.168.1.0/24"
	top.Links[1].Limit[1] = 42
	if saved.matches(c, top) {
		t.Fatal("bandwidth cap not detected")
	}
	var fw Firewall
	dummy := func(s string) error { return nil }
	if e := fw.install(c, top, "", "first\n", dummy); e != nil {
		t.Fatal(e)
	}
	stamp, live := fw.last, fw.live
	bad := errors.New("transaction failed")
	if e := fw.refresh("new\n", livePolicy{}, stamp.Add(time.Minute), func(s string) error { return bad }); !errors.Is(e, bad) {
		t.Fatal(e)
	}
	if fw.body != "" || fw.pick != "first\n" || fw.live != live || fw.last != stamp {
		t.Fatal("failed batch committed cache or failed to force reinstall")
	}
}

func BenchmarkNftStaticGuard(b *testing.B) {
	for _, n := range []int{2, 16} {
		c, top := incrementalCase()
		for i := len(top.Links); i < n; i++ {
			l := *top.Links[1]
			l.ID = i + 1
			top.Links = append(top.Links, &l)
		}
		b.Run(fmt.Sprintf("render/%d", n), func(b *testing.B) {
			base := rules(c, top, features{true, true})
			b.ReportAllocs()
			for b.Loop() {
				if rules(c, top, features{true, true}) != base {
					b.Fatal("unstable")
				}
			}
		})
		b.Run(fmt.Sprintf("snapshot/%d", n), func(b *testing.B) {
			p := basePolicyFor(c, top)
			b.ReportAllocs()
			for b.Loop() {
				if !p.matches(c, top) {
					b.Fatal("unstable")
				}
			}
		})
	}
}

func TestNFTTopologyMembersCommitAtomically(t *testing.T) {
	c, top := incrementalCase()
	var fw Firewall
	var script string
	calls := 0
	capture := func(s string) error { calls++; script = s; return nil }
	if e := fw.install(c, top, "", choices(c, top), capture); e != nil {
		t.Fatal(e)
	}
	// Snapshot must be detached from a caller which mutates in place.
	top.Links[1].Paths = [2]Path{}
	top.Links[1].Health = [2]Health{}
	top.LAN[0] = "br-guest"
	top.Local[0][0] = "172.16.1.0/24"
	if !fw.base.matches(c, top) || fw.members.matches(top) {
		t.Fatal("topology is not membership-only")
	}
	stamp := fw.last.Add(time.Second)
	errWanted := errors.New("reject batch")
	if e := fw.refreshTopology(choices(c, top), livePolicyFor(c, top), top, stamp, func(s string) error { return errWanted }); !errors.Is(e, errWanted) || fw.members.matches(top) {
		t.Fatal("failed batch committed membership")
	}
	// Test a fresh installation followed by one joint delta.
	c, top = incrementalCase()
	if e := fw.install(c, top, "", choices(c, top), capture); e != nil {
		t.Fatal(e)
	}
	top.Links[1].Paths = [2]Path{}
	top.Links[1].Health = [2]Health{}
	top.LAN[0] = "br-guest"
	top.Local[0][0] = "172.16.1.0/24"
	calls = 0
	stamp = fw.last.Add(time.Second)
	if e := fw.refreshTopology(choices(c, top), livePolicyFor(c, top), top, stamp, capture); e != nil || calls != 1 {
		t.Fatal(e, calls)
	}
	for _, want := range []string{`lan_ifaces { "br-guest" }`, `wan_ifaces { "wan1" }`, "local4 { 172.16.1.0/24 }", "route4 { 0x4e4d0001 }", "route6 { 0x4e4d0001 }", "flush chain inet net_merge select4"} {
		if !strings.Contains(script, want) {
			t.Fatalf("missing %s:\n%s", want, script)
		}
	}
	for _, no := range []string{"delete table", "flush table", "limit rate", "steer", "wan2", "local6"} {
		if strings.Contains(script, no) {
			t.Fatalf("unexpected %s:\n%s", no, script)
		}
	}
	if e := fw.refreshTopology(choices(c, top), livePolicyFor(c, top), top, stamp, capture); e != nil || calls != 1 {
		t.Fatal("unchanged topology called nft", calls, e)
	}
}
