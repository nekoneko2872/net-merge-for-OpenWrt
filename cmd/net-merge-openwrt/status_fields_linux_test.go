package main

import (
	"testing"
	"time"
)

func TestStatusFamilyAndDecision(t *testing.T) {
	now := time.Unix(1700000000, 0)
	c := Config{IPv6: true, Failover: true}
	a := &Link{Policy: Policy{Priority: 1}}
	b := &Link{Policy: Policy{Priority: 2}}
	a.Paths[0].Index = 2
	b.Paths[0].Index = 3
	a.Health[0] = Health{Live: true, Missed: 1, RTT: 15 * time.Millisecond, Jitter: 3 * time.Millisecond, Last: now}
	b.Health[0].Live = true
	top := Topology{Default: 2, Links: []*Link{a, b}}
	if p := probeSnapshot(a, 0, true); p != (probeStatus{"up", 15, 3, 1, now.Unix()}) {
		t.Fatal(p)
	}
	if p := probeSnapshot(a, 1, true); p.State != "no-path" || p.LastOK != 0 {
		t.Fatal(p)
	}
	if p := probeSnapshot(a, 1, false); p.State != "off" {
		t.Fatal(p)
	}
	if s := selectionReason(c, top, b); s != "standby" {
		t.Fatal(s)
	}
	b.Health[0].Live = false
	c.Pause = true
	if s := selectionReason(c, top, a); s != "auto-pause" {
		t.Fatal(s)
	}
	a.Share = 1024
	if s := selectionReason(c, top, a); s != "adaptive" {
		t.Fatal(s)
	}
	c.Manual = true
	if s := selectionReason(c, top, a); s != "weighted" {
		t.Fatal(s)
	}
}
