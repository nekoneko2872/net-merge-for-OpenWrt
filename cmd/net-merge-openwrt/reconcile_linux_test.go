package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vishvananda/netlink"
)

func testForwardingSnapshot() Topology {
	l := &Link{Policy: Policy{ID: 1, Name: "wan"}, Key: "wan"}
	l.Paths[0] = Path{Dev: "wan0", Index: 7, IP: "192.0.2.2", GW: "192.0.2.1"}
	return Topology{Links: []*Link{l}, LAN: []string{"br-lan"}, Default: 7}
}

func TestReconcileReadGraceAndRecovery(t *testing.T) {
	var d Controller
	now := time.Unix(2000, 0)
	clock := func() time.Time { return now }
	fresh := func(Config) (Topology, error) { return testForwardingSnapshot(), nil }
	ok := func(Config, Topology, bool) error { return nil }
	fail := func(Config) (Topology, error) { return Topology{}, snapshotReadError{errors.New("ubus timed out")} }
	if err := d.reconcile(clock, fresh, ok); err != nil {
		t.Fatal(err)
	}
	old := d.topo.Links[0]
	old.Health[0].Live = true
	now = now.Add(30 * time.Second)
	if err := d.reconcile(clock, fail, ok); err != nil {
		t.Fatal(err)
	}
	if d.topo.Links[0] != old || !old.Health[0].Live || d.refresh != now.Add(snapshotRetry) || d.snapshot.failures != 1 {
		t.Fatalf("lost a verified WAN on one read failure: %+v", d.snapshot)
	}
	now = now.Add(snapshotRetry)
	if err := d.reconcile(clock, fresh, ok); err != nil {
		t.Fatal(err)
	}
	if d.topo.Links[0] != old || !old.Health[0].Live || d.snapshot != (snapshotGrace{verified: true}) {
		t.Fatal("recovery rebuilt healthy topology")
	}

	// A route dump failure following an identical complete netifd snapshot is also soft.
	d.refresh = time.Time{}
	if err := d.reconcile(clock, fresh, func(Config, Topology, bool) error { return snapshotReadError{netlink.ErrDumpInterrupted} }); err != nil || d.snapshot.failures != 1 {
		t.Fatal("unmodified interrupted netlink dump did not receive grace", err)
	}
}

func TestReconcileConfirmedChangeNeverKept(t *testing.T) {
	ro := snapshotReadError{errors.New("dump interrupted")}
	noChange := func(Config) (Topology, error) { return testForwardingSnapshot(), nil }
	for _, tc := range []struct {
		name  string
		read  func(Config) (Topology, error)
		apply func(Config, Topology, bool) error
	}{
		{"wan gone", func(Config) (Topology, error) {
			s := testForwardingSnapshot()
			s.Links[0].Paths[0] = Path{}
			return s, nil
		}, func(Config, Topology, bool) error { return ro }},
		{"wan gone before address dump", func(Config) (Topology, error) {
			s := testForwardingSnapshot()
			s.Links[0].Paths[0] = Path{}
			return s, ro
		}, nil},
		{"local prefix changed", func(Config) (Topology, error) {
			s := testForwardingSnapshot()
			s.Local[0] = []string{"10.0.0.0/8"}
			return s, nil
		}, func(Config, Topology, bool) error { return ro }},
		{"foreign rule conflict", noChange, func(Config, Topology, bool) error { return errors.New("policy rule conflict") }},
		{"write failed", noChange, func(Config, Topology, bool) error { return errors.New("route add failed") }},
		{"shared device", func(Config) (Topology, error) { return Topology{}, errors.New("shared LAN or WAN device") }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Controller{topo: testForwardingSnapshot(), snapshot: snapshotGrace{verified: true}}
			if err := d.reconcile(time.Now, tc.read, tc.apply); err == nil || d.snapshot.verified {
				t.Fatalf("unsafe grace for %s", tc.name)
			}
		})
	}
}

func TestReconcileReadGraceBounded(t *testing.T) {
	now := time.Unix(3000, 0)
	clock := func() time.Time { return now }
	ro := snapshotReadError{errors.New("ubus unavailable")}
	fail := func(Config) (Topology, error) { return Topology{}, ro }
	var d Controller
	if err := d.reconcile(clock, fail, nil); err == nil {
		t.Fatal("grace on startup without verified policy")
	}
	d.snapshot.verified = true
	for i := 0; i < 2; i++ {
		d.refresh = time.Time{} // an early hotplug notification must not extend the deadline or reset retries
		if err := d.reconcile(clock, fail, nil); err != nil {
			t.Fatal(err)
		}
	}
	d.refresh = time.Time{}
	if err := d.reconcile(clock, fail, nil); err == nil {
		t.Fatal("unbounded retry on event burst")
	}
	d.snapshot.verified = true
	d.refresh = time.Time{}
	if err := d.reconcile(clock, func(Config) (Topology, error) { now = now.Add(snapshotGraceLimit); return Topology{}, ro }, nil); err == nil {
		t.Fatal("time blocked in read was not counted toward grace limit")
	}
}

func TestReadRoutePlanSeparatesDriftAndReadFailure(t *testing.T) {
	topo := testForwardingSnapshot()
	// Mark only family 4 desired; read 6 because IPv6 monitoring is enabled.
	c := Config{IPv6: true}
	ruleSnapshot := func(f int) ([]netlink.Rule, error) {
		if f == families[0] {
			return []netlink.Rule{*rule(f, 0, true), *rule(f, 1, false)}, nil
		}
		return nil, netlink.ErrDumpInterrupted
	}
	rt := tableRoute(families[0], topo.Links[0].Paths[0], routeBase+1, c.MTU)
	for _, tc := range []struct {
		name   string
		routes []netlink.Route
		soft   bool
	}{
		{"consistent", []netlink.Route{rt}, true},
		{"missing route before interrupted second family", nil, false},
		{"foreign route", []netlink.Route{{Table: routeBase + 1, Protocol: 72}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work, err := readRoutePlan(c, topo, false, ruleSnapshot, func(int) ([]netlink.Route, error) { return tc.routes, nil })
			var ro snapshotReadError
			if work != nil || err == nil || errors.As(err, &ro) != tc.soft {
				t.Fatalf("unexpected plan=%d error=%v (soft=%v)", len(work), err, errors.As(err, &ro))
			}
		})
	}
	// The rules were read completely: missing a desired rule is already a
	// contradiction even if the route listing of that same family fails next.
	work, err := readRoutePlan(c, topo, false, func(int) ([]netlink.Rule, error) { return nil, nil }, func(int) ([]netlink.Route, error) { return nil, netlink.ErrDumpInterrupted })
	var ro snapshotReadError
	if work != nil || err == nil || errors.As(err, &ro) {
		t.Fatal("known missing rule retained on interrupted route dump", err)
	}
}

// Exercise the daemon's real ubus command/error path and tick, with nft
// confined to a logging stub (never mutate the host's network).
func TestStepRetainsForwardingThroughOneFailedUbusDump(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"ubus": "#!/bin/sh\nexit 1\n",
		"nft":  "#!/bin/sh\n/bin/cat >/dev/null\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	d := Controller{c: Config{Interval: 5, Misses: 3, UDPMax: 64, Failover: true}, statusWriter: func(string, []byte) error { return nil }}
	topo := testForwardingSnapshot()
	l := topo.Links[0]
	l.Paths[0].Dev = "lo" // known counter device in the isolated test
	l.Health[0] = Health{Live: true, Last: time.Now(), Next: time.Now().Add(time.Hour)}
	d.updateTopology(topo)
	d.snapshot.verified = true
	d.refresh = time.Now().Add(time.Hour)
	d.write = time.Now()
	if err := d.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.refresh = time.Time{} // next tick consults the failing ubus stub
	if err := d.step(t.Context()); err != nil {
		t.Fatalf("failed read reached daemon-wide cleanup: %v", err)
	}
	if d.fw.body == "" || d.topo.Links[0] != l || !l.Health[0].Live || d.snapshot.failures != 1 {
		t.Fatal("lost known forwarding state")
	}
	d.snapshot.until = time.Now().Add(-time.Second)
	if err := d.step(t.Context()); err == nil || d.snapshot.verified {
		t.Fatal("expired grace did not enter hard-error path")
	}
}
