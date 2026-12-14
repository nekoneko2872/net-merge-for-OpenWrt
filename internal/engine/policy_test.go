package engine

import (
	"context"
	"net"
	"net-merge/internal/nics"
	"testing"
	"time"
)

func TestRoutingPoliciesAndQuotaFallback(t *testing.T) {
	s := NewScheduler([]nics.Nic{nic("home", "127.0.0.1", 1), nic("phone", "127.0.0.2", 1), nic("off", "127.0.0.3", 100)})
	for _, sl := range s.slots {
		s.SetState(sl, Fam4, true)
	}
	s.SetPolicies(map[string]LinkPolicy{"phone": {Mode: "backup", Metered: true}, "off": {Mode: "excluded"}})
	pick := func(route Route) *Slot {
		sl := s.AcquireRoute(Fam4, nil, route)
		if sl != nil {
			s.Release(sl)
		}
		return sl
	}
	if sl := pick(Route{}); sl == nil || sl.Name != "home" {
		t.Fatal("primary link not preferred")
	}
	if sl := pick(Route{Adapter: "phone"}); sl == nil || sl.Name != "phone" {
		t.Fatal("pinned application ignored")
	}
	s.SetPolicies(map[string]LinkPolicy{"home": {Blocked: true}, "phone": {Mode: "backup"}, "off": {Mode: "excluded"}})
	if sl := pick(Route{}); sl == nil || sl.Name != "phone" {
		t.Fatal("quota did not stop new flows on home")
	}
	if sl := pick(Route{Adapter: "home", Fallback: false}); sl != nil {
		t.Fatal("strict pin bypassed quota")
	}
	if sl := pick(Route{Adapter: "home", Fallback: true}); sl == nil || sl.Name != "phone" {
		t.Fatal("fallback failed")
	}
	s.SetPolicies(map[string]LinkPolicy{"home": {Blocked: true}, "phone": {Blocked: true}, "off": {Mode: "excluded"}})
	if pick(Route{}) != nil {
		t.Fatal("all-blocked policy leaked traffic")
	}
}
func TestLatencyAndSaveDataPresets(t *testing.T) {
	s := NewScheduler([]nics.Nic{nic("fast", "127.0.0.1", 10), nic("responsive", "127.0.0.2", 1)})
	s.slots[0].rtt[Fam4] = 100 * time.Millisecond
	s.slots[1].rtt[Fam4] = 10 * time.Millisecond
	sl := s.AcquireRoute(Fam4, nil, Route{LowLatency: true})
	if sl.Name != "responsive" {
		t.Fatal("latency preset ignored RTT")
	}
	s.Release(sl)
	s.SetPolicies(map[string]LinkPolicy{"fast": {Metered: true}})
	sl = s.AcquireRoute(Fam4, nil, Route{SaveData: true})
	if sl.Name != "responsive" {
		t.Fatal("save-data preset preferred metered link")
	}
	s.Release(sl)
}
func TestStaleProbeAndRecreatedInterface(t *testing.T) {
	n := nic("tether", "10.0.0.1", 1)
	n.Index = 10
	s := NewScheduler([]nics.Nic{n})
	old := s.slots[0]
	addr := old.addr.Load()
	n.IP = net.ParseIP("10.1.0.1")
	s.Update([]nics.Nic{n})
	s.SetProbeResult(old, Fam4, addr, false, 0)
	if old.state[Fam4] != stateUnknown {
		t.Fatal("old DHCP probe overwrote new state")
	}
	n.Index = 11
	s.Update([]nics.Nic{n})
	if len(s.slots) != 1 || s.slots[0].Index != 11 {
		t.Fatal("same-name replacement retained old egress index")
	}
}
func TestUDPTracksBusySessionsAndReleasesExactlyOnce(t *testing.T) {
	s := NewScheduler([]nics.Nic{nic("A", "127.0.0.1", 1), nic("B", "127.0.0.2", 1)})
	s.SetAuto(true)
	b := NewBalancer(s)
	b.MaxUDPSessions = 2
	first, err := b.ListenUDP(context.Background(), Fam4)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := b.ListenUDP(context.Background(), Fam4)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if first.(*slotPacketConn).sl == second.(*slotPacketConn).sl {
		t.Fatal("UDP sessions did not participate in balancing")
	}
	if _, err = b.ListenUDP(context.Background(), Fam4); err == nil {
		t.Fatal("UDP memory admission limit ignored")
	}
	first.Close()
	first.Close()
	if b.udpSessions.Load() != 1 {
		t.Fatal("UDP session release was not idempotent")
	}
	third, err := b.ListenUDP(context.Background(), Fam4)
	if err != nil {
		t.Fatal(err)
	}
	third.Close()
	second.Close()
	for _, sl := range s.slots {
		if sl.active.Load() != 0 || sl.busy(Fam4) != 0 {
			t.Fatal("closed UDP flow retained balancing resources")
		}
	}
}
func TestExcludedIPv4LinkDoesNotDisableIPv6(t *testing.T) {
	a := nic("A", "10.0.0.1", 1)
	a.IP6 = net.ParseIP("2001:db8::1")
	s := NewScheduler([]nics.Nic{a, nic("B", "10.0.0.2", 1)})
	s.SetPolicies(map[string]LinkPolicy{"B": {Mode: "excluded"}})
	if !s.V6CoversAll() {
		t.Fatal("excluded IPv4-only adapter disabled IPv6")
	}
}
