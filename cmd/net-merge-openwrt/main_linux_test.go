package main

import (
	"errors"
	"fmt"
	"net-merge/internal/engine"
	"strings"
	"testing"
	"time"
)

func TestProcCounts(t *testing.T) {
	data := fmt.Sprintf("ipv4 2 tcp 6 100 ESTABLISHED src=192.0.2.1 mark=%d use=1\n"+
		"ipv6 10 udp 17 30 src=::1 mark=%d use=2\n"+
		"udp 17 10 mark=0x4e4d0010\n"+
		"ipv4 2 udp 17 30 mark=0\nipv4 2 udp 17 30 mark=%d\n", tag+1, tag+1, tag+17)
	v, ok := readTable(strings.NewReader(data))
	if !ok || v.active[1] != 2 || v.udp[1] != 1 || v.udp[16] != 1 || v.active[0] != 0 {
		t.Fatal(v, ok)
	}
	for _, suffix := range []string{"tcp 6 20 use=2\n", "tcp mark=bad\n", strings.Repeat("x", 70000)} {
		if partial, ok := readTable(strings.NewReader(data + suffix)); ok || partial != (totals{}) {
			t.Fatal("incomplete snapshot", partial)
		}
	}
	if v, ok := readTable(strings.NewReader("")); !ok || v != (totals{}) {
		t.Fatal("empty table")
	}
	l := &Link{Policy: Policy{ID: 1}, Connections: 15, UDP: 8}
	var c Counts
	if c.apply(Topology{Links: []*Link{l}}) != "" || l.Connections != 0 || l.UDP != 0 {
		t.Fatal("stale counts")
	}
}

func TestOptionalRules(t *testing.T) {
	c := Config{UDPMax: 16, UDPTimeout: 60}
	top := Topology{Links: []*Link{{Policy: Policy{ID: 1}, UDP: 16}}}
	unsupported := errors.New("unsupported")
	for _, want := range []features{{true, true}, {false, true}, {true, false}, {}} {
		var fw Firewall
		err := fw.install(c, top, "", func(batch string) error {
			if !want.connlimit && strings.Contains(batch, "ct count") ||
				!want.timeout && strings.Contains(batch, "ct timeout") {
				return unsupported
			}
			return nil
		})
		if err != nil || fw.features != want || !fw.live.blockUDP || !strings.Contains(fw.body, "ct mark 0 meta l4proto @blocked_l4 return") ||
			!strings.Contains(fw.body, "jump select4") || !strings.Contains(fw.pick, "flush chain") {
			t.Fatalf("want %+v, got %+v, %v", want, fw.features, err)
		}
	}
	var fw Firewall
	if err := fw.install(c, top, "", func(string) error { return unsupported }); err == nil || fw.body != "" {
		t.Fatal("masked failure of mandatory rules")
	}
}

func TestAllocation(t *testing.T) {
	a, b := &Link{Policy: Policy{ID: 1, Weight: 1, Priority: 1}}, &Link{Policy: Policy{ID: 2, Weight: 3, Priority: 1}}
	a.Health[0].Live = true
	b.Health[0].Live = true
	a.Paths[0].Index = 2
	b.Paths[0].Index = 3
	top := Topology{Links: []*Link{a, b}, Default: 2}
	c := Config{Manual: true, Failover: true}
	if x := shares(c, top, false); x[0] != 256 || x[1] != 768 {
		t.Fatal(x)
	}
	c.Manual = false
	a.Score = engine.KernelScore{Weight: 10, Game: 1}
	b.Score = engine.KernelScore{Weight: 1, Game: 2}
	if x := shares(c, top, false); x[0] <= x[1] || x[0]+x[1] != 1024 {
		t.Fatal(x)
	}
	if x := shares(c, top, true); x[1] != 1024 {
		t.Fatal(x)
	}
	a.Priority = 2
	if x := shares(c, top, false); x[1] != 1024 {
		t.Fatal(x)
	}
	b.Health[0].Live = false
	c.Failover = false
	if x := shares(c, top, false); x[0]+x[1] != 0 {
		t.Fatal("backup used while failover disabled", x)
	}
	c.Failover = true
	if x := shares(c, top, false); x[0] != 1024 {
		t.Fatal(x)
	}
	c.Pause = true
	if x := shares(c, top, false); x[0] != 0 {
		t.Fatal(x)
	}
	top.Default = 3
	if x := shares(c, top, false); x[0] != 1024 {
		t.Fatal(x)
	}
	if strings.Contains(allocationFor(c, top).render(top), "flush table") {
		t.Fatal("weight change discarded state")
	}
}
func TestPolicyInput(t *testing.T) {
	v := map[string]options{"main": {".type": "global"}, "a": {".type": "uplink", "network": "wan", "slot": "1"}}
	if _, e := parseConfig(v); e != nil {
		t.Fatal(e)
	}
	v["b"] = options{".type": "uplink", "network": "wan2", "slot": "1"}
	if _, e := parseConfig(v); e == nil {
		t.Fatal("duplicate ID")
	}
	v["b"]["slot"] = "2"
	for _, n := range []string{"lan", "eth0;", "bad\n", "a b"} {
		v["b"]["network"] = n
		if _, e := parseConfig(v); e == nil {
			t.Fatal(n)
		}
	}
}
func TestPreserveForeignRule(t *testing.T) {
	r := rule(families[0], 1, false)
	if !ours(*r) {
		t.Fatal("owned rule not detected")
	}
	r.Protocol = 0
	if ours(*r) {
		t.Fatal("foreign rule")
	}
}

func TestMissingDeviceDoesNotWithdrawHealthyUplink(t *testing.T) {
	now := time.Now()
	makeLink := func(slot int, device string) *Link {
		return &Link{
			Policy: Policy{ID: slot, Priority: 1, Weight: 1},
			Paths:  [2]Path{{Dev: device, Index: slot}},
			Health: [2]Health{{Live: true}},
			Total:  [2]uint64{1000, 500}, Sampled: now.Add(-time.Second),
		}
	}
	fiber, usb := makeLink(1, "fiber"), makeLink(2, "usb")
	usb.Paths[1], usb.Health[1] = Path{Dev: "usb", Index: 2}, Health{Live: true}
	top := Topology{Links: []*Link{fiber, usb}}
	if !sampleCounters(top, map[string][2]uint64{"fiber": {1200, 600}}, now) {
		t.Fatal("missing USB device did not trigger a refresh")
	}
	if usb.Health[0].Live || usb.Health[1].Live || usb.Paths[0].Index != 0 || usb.Paths[1].Index != 0 {
		t.Fatal("missing USB paths still eligible")
	}
	if !fiber.Health[0].Live || fiber.Rate != ([2]float64{200, 100}) {
		t.Fatal("healthy WAN's health and samples were not retained", fiber)
	}
	c := Config{Manual: true, Failover: true}
	if w := shares(c, top, false); w[0] != bucketCount || w[1] != 0 {
		t.Fatal("healthy WAN does not carry all new flows", w)
	}
}

func TestUplinkMeasurementSelection(t *testing.T) {
	vals := map[string]options{
		"main": {".type": "global"},
		"a":    {".type": "uplink", "slot": "1", "network": "wan"},
		"b":    {".type": "uplink", "slot": "2", "network": "usb", "measure": "0"},
	}
	c, e := parseConfig(vals)
	if e != nil || len(c.WAN) != 2 || !c.WAN[0].Measure || c.WAN[1].Measure {
		t.Fatalf("bad measurement defaults/selection: %+v %v", c, e)
	}
	a := &Link{Policy: c.WAN[0], Paths: [2]Path{{Index: 1}}}
	b := &Link{Policy: c.WAN[1], Paths: [2]Path{{Index: 2}}}
	down := &Link{Policy: Policy{Measure: true}}
	if n := measurementCount(Topology{Links: []*Link{a, b, down}}); n != 1 {
		t.Fatal("wanted only one eligible IPv4 uplink, got", n)
	}
}

func TestGameMatchesOnlySelectedClient(t *testing.T) {
	g := options{".type": "global", "game": "1", "game_clients": "192.168.1.20   192.168.1.10"}
	c, e := parseConfig(map[string]options{"main": g})
	if e != nil {
		t.Fatal(e)
	}
	a := &Link{Policy: Policy{ID: 1, Weight: 1, Priority: 1}, Health: [2]Health{{Live: true}}, Score: engine.KernelScore{Game: 1}}
	b := &Link{Policy: Policy{ID: 2, Weight: 1, Priority: 1}, Health: [2]Health{{Live: true}}, Score: engine.KernelScore{Game: 2}}
	c.Manual = true
	top := Topology{Links: []*Link{a, b}}
	sel := allocationFor(c, top)
	out := sel.render(top)
	sel.publish(top)
	if !strings.Contains(out, "ip saddr { 192.168.1.10, 192.168.1.20 } meta l4proto udp ct mark set 0x4e4d0002 return") ||
		!strings.Contains(out, "ct mark set numgen random mod 1024") || a.Share != 512 || b.Share != 512 ||
		a.GameShare != 0 || b.GameShare != bucketCount {
		t.Fatal(out, a, b)
	}
	if strings.Contains(allocationFor(c, Topology{}).render(Topology{}), "return return") {
		t.Fatal("empty uplink selection must use valid nft syntax")
	}
	for _, invalid := range []string{"192.168.1.0/24", "192.168.1.20; drop", "2001:db8::1"} {
		g["game_clients"] = invalid
		if _, e := parseConfig(map[string]options{"main": g}); e == nil {
			t.Fatal("accepted invalid game client:", invalid)
		}
	}
}
