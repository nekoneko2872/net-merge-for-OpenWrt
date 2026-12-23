package main

import (
	"context"
	"encoding/json"
	"net/netip"
	"reflect"
	"testing"
	"time"
)

func TestPDOnlyUsesActualAddressFromAssignedLAN(t *testing.T) {
	// netifd network.interface dump shape (PD on WAN, local-address on LAN).
	var n Interface
	err := json.Unmarshal([]byte(`{"interface":"wan6","up":true,"l3_device":"eth-test","ipv6-address":[{"address":"fe80::ffff","mask":64}],"ipv6-prefix":[{"address":"2001:db8:aa00::","mask":56,"assigned":{"lan":{"address":"2001:db8:aa00:4::","mask":64}}}],"route":[{"target":"::","mask":0,"source":"2001:db8:c::/64","nexthop":"fe80::8"},{"target":"::","mask":0,"source":"2001:db8:aa00::/56","nexthop":"fe80::1"}]}`), &n)
	if err != nil {
		t.Fatal(err)
	}
	locals := map[string][]netip.Addr{
		"lan":       {netip.MustParseAddr("fd00::1"), netip.MustParseAddr("2001:db8:cc00::2"), netip.MustParseAddr("2001:db8:aa00:5::1")},
		"unrelated": {netip.MustParseAddr("2001:db8:aa00:4::1")},
	}
	resolve := func(p []delegatedPrefix, usable func(netip.Addr) bool) netip.Addr {
		return selectPDSource(p, locals, usable)
	}
	if p := pathOnDevice(n, 1, 7, resolve); p.Index != 0 {
		t.Fatalf("accepted unrelated/unassigned LAN address: %+v", p)
	}
	locals["lan"] = append(locals["lan"], netip.MustParseAddr("2001:db8:aa00:4::7"))
	if p := pathOnDevice(n, 1, 7, resolve); p.IP != "2001:db8:aa00:4::7" || p.Index != 7 || p.GW != "fe80::1" || !reflect.DeepEqual(p.Sources, []string{"2001:db8:aa00::/56"}) {
		t.Fatalf("PD-only path: %+v", p)
	}
	zero := int64(0)
	n.Delegated[0].Preferred = &zero
	if p := pathOnDevice(n, 1, 7, resolve); p.Index != 0 {
		t.Fatalf("picked deprecated PD %+v", p)
	}
}

func TestIPv6CanonicalSourceChanges(t *testing.T) {
	n := Interface{Device: "wan", V6: []Address{{Address: "2001:db8:1::c"}, {Address: "2001:db8:1::1"}, {Address: "2001:db8:1::c"}}, Delegated: []delegatedPrefix{{Address: Address{Address: "2001:db8:1::2", Mask: 64}}, {Address: Address{Address: "2001:0db8:1::", Mask: 64}}}, Routes: []Route{{Target: "::", Nexthop: "fe80::1"}}}
	want := pathOnDevice(n, 1, 5, nil)
	if want.IP != "2001:db8:1::1" || !reflect.DeepEqual(want.Sources, []string{"2001:db8:1::/64"}) {
		t.Fatal(want)
	}
	n.V6[0], n.V6[1] = n.V6[1], n.V6[0]
	n.Delegated[0], n.Delegated[1] = n.Delegated[1], n.Delegated[0]
	if got := pathOnDevice(n, 1, 5, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("order changed path %+v/%+v", got, want)
	}
}

func TestFamilyIsolatedHotplug(t *testing.T) {
	now := time.Now()
	link := &Link{Policy: Policy{ID: 1, Name: "wan"}, Key: "wan//eth0/192.0.2.1/192.0.2.2///", Paths: [2]Path{{Dev: "eth0", IP: "192.0.2.1", GW: "192.0.2.2", Index: 5}, {Dev: "eth0", IP: "2001:db8::1", GW: "fe80::1", Index: 5, Sources: []string{"2001:db8::/64"}}}}
	d := Controller{}
	d.updateTopology(Topology{Links: []*Link{link}})
	sched := d.sched
	h := Health{Live: true, Last: now, Next: now.Add(time.Hour), RTT: 42 * time.Millisecond, Missed: 1}
	link.Health = [2]Health{h, h}
	c4, x4 := context.WithCancel(context.Background())
	defer x4()
	c6, x6 := context.WithCancel(context.Background())
	defer x6()
	j4 := &probeJob{link: link, family: 0, cancel: x4}
	j6 := &probeJob{link: link, family: 1, cancel: x6}
	d.probes.pending[1] = [2]*probeJob{j4, j6}
	updated := *link
	updated.Paths[1].Sources = []string{"2001:db8::1/128", "2001:db8:2::/64"}
	d.updateTopology(Topology{Links: []*Link{&updated}})
	if d.sched != sched || d.topo.Links[0] != link || link.Health != [2]Health{h, h} || c4.Err() != nil || c6.Err() != nil {
		t.Fatal("prefix-only edit disrupted live jobs")
	}
	updated.Paths[1].IP = "2001:db8:2::1"
	d.updateTopology(Topology{Links: []*Link{&updated}})
	if d.sched != sched || d.topo.Links[0] != link || link.Health[0] != h || link.Health[1] != (Health{}) || c4.Err() != nil || c6.Err() == nil {
		t.Fatal("v6-only renewal disrupted v4 or retained stale v6")
	}
	if d.probes.apply(probeResult{job: j6, start: now, end: now, ok: true}, Config{Interval: 5, Misses: 3}) || link.Health[1].Live {
		t.Fatal("stale completion resurrected v6")
	}
	link.Health[1] = h
	updated.Paths[0] = Path{}
	updated.Key = "wan///////"
	d.updateTopology(Topology{Links: []*Link{&updated}})
	if d.sched == sched || c4.Err() == nil || link.Health[0] != (Health{}) || link.Health[1] != h {
		t.Fatal("v4 unplug disrupted v6")
	}
}

func TestDefaultRouteSelectsCompatibleSource(t *testing.T) {
	n := Interface{Device: "wan", V6: []Address{{Address: "2001:db8:1::1"}, {Address: "2001:db8:2::1"}}, Routes: []Route{{Target: "::", Source: "2001:db8:2::/64", Nexthop: "fe80::9"}}}
	p := pathOnDevice(n, 1, 3, nil)
	if p.IP != "2001:db8:2::1" || p.GW != "fe80::9" {
		t.Fatalf("source-constrained default ignored: %+v", p)
	}
}
