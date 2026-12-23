package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestAllocationDeadbandAndHeartbeat(t *testing.T) {
	c, top := incrementalCase()
	c.Manual = false
	a, b := top.Links[0], top.Links[1]
	a.Score.Weight, b.Score.Weight = 1, 1
	var fw Firewall
	if err := fw.install(c, top, "", func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	start := fw.last
	heartbeats, rerenders := 0, 0
	run := func(s string) error {
		if strings.Contains(s, "flush chain inet net_merge select4") {
			rerenders++
		}
		if strings.Contains(s, "flush set inet net_merge alive") {
			heartbeats++
		}
		return nil
	}
	for tick := 1; tick <= 60; tick++ {
		weight := 508
		if tick%2 == 0 {
			weight = 516
		}
		a.Score.Weight, b.Score.Weight = float64(weight), float64(bucketCount-weight)
		if goal := shares(c, top, false); goal[0] != weight {
			t.Fatalf("unexpected goal: %v", goal)
		}
		if err := fw.refreshTopology(c, top, start.Add(time.Duration(tick)*2*time.Second), run); err != nil {
			t.Fatal(err)
		}
		if a.Share != 512 || b.Share != 512 {
			t.Fatalf("published uncommitted weights %d/%d", a.Share, b.Share)
		}
	}
	if heartbeats != 12 || rerenders != 0 {
		t.Fatalf("120s: heartbeats=%d selector updates=%d", heartbeats, rerenders)
	}
	// Several increments smaller than the band must eventually pass the LAST
	// installed split. A failed nft commit never changes the reported mix.
	now := start.Add(121 * time.Second)
	for _, w := range []int{516, 520, 522} {
		a.Score.Weight, b.Score.Weight = float64(w), float64(1024-w)
		if err := fw.refreshTopology(c, top, now, run); err != nil {
			t.Fatal(err)
		}
	}
	if rerenders != 0 || a.Share != 512 {
		t.Fatal("premature rebalance", rerenders, a.Share)
	}
	a.Score.Weight, b.Score.Weight = 523, 501
	bad := errors.New("nft rejected transaction")
	if err := fw.refreshTopology(c, top, now, func(string) error { return bad }); !errors.Is(err, bad) || a.Share != 512 || fw.selected.split[0] != 512 {
		t.Fatal("published failed transaction")
	}
	if err := fw.install(c, top, "", run); err != nil || a.Share != 523 {
		t.Fatal("failed to publish freshly installed mix")
	}
}

func TestAllocationImmediateControlChanges(t *testing.T) {
	for _, k := range []string{"zero", "new", "manual", "manual-weight", "auto-weight", "priority", "failover", "v6-health", "new-lan", "game"} {
		t.Run(k, func(t *testing.T) {
			c, top := incrementalCase()
			c.Manual = false
			a, b := top.Links[0], top.Links[1]
			a.Score.Weight, b.Score.Weight = 1, 1
			if k == "zero" {
				a.Score.Weight, b.Score.Weight = 1, 1023
			}
			if k == "new" {
				a.Health[0].Live = false
				a.Score.Weight, b.Score.Weight = 1, 1023
			}
			if k == "manual-weight" || k == "auto-weight" {
				a.Weight, b.Weight = 128, 128
				c.Manual = k == "manual-weight"
			}
			if k == "game" {
				c.Game = true
				a.Score.Game, b.Score.Game = 2, 1
			}
			if k == "manual" {
				a.Score.Weight, b.Score.Weight = 518, 506
			}
			var fw Firewall
			if err := fw.install(c, top, "", func(string) error { return nil }); err != nil {
				t.Fatal(err)
			}
			a.Score.Weight, b.Score.Weight = 513, 511
			switch k {
			case "zero":
				a.Health[0].Live = false
			case "new":
				a.Health[0].Live = true
				a.Score.Weight, b.Score.Weight = 1, 1023
			case "manual":
				c.Manual = true
			case "manual-weight", "auto-weight":
				a.Weight = 129
			case "priority":
				a.Priority++
				b.Priority++
			case "failover":
				c.Failover = false
			case "v6-health":
				b.Health[1].Live = false
			case "new-lan":
				top.LAN = []string{"br-guest"}
			case "game":
				a.Score.Game, b.Score.Game = 1, 2
			}
			var batch string
			if err := fw.refreshTopology(c, top, fw.last.Add(time.Second), func(s string) error { batch = s; return nil }); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(batch, "flush chain inet net_merge select4") || a.Share != shares(c, top, false)[0] {
				t.Fatal("held control change", k, batch, a.Share)
			}
			if k == "game" && b.GameShare != bucketCount {
				t.Fatal("game route not published")
			}
		})
	}
}

func TestSteerEstablishedOrder(t *testing.T) {
	c, top := incrementalCase()
	s := strings.SplitN(rules(c, top, features{true, true}), " chain steer {", 2)[1]
	port := strings.Index(s, "tcp dport { 22, 53 } return")
	fast := strings.Index(s, "ct state established goto restore_mark")
	gate := strings.Index(s, "meta l4proto @blocked_l4")
	admit := strings.Index(s, "ct count over")
	classify := strings.Index(s, "jump select4")
	restore := strings.Index(s, "jump restore_mark")
	timeout := strings.Index(s, "ct timeout set")
	if !(port >= 0 && port < fast && fast < gate && gate < admit && admit < classify && classify < restore && restore < timeout) {
		t.Fatal(s)
	}
	for _, guard := range []string{"ct direction reply return", "meta mark != 0 return", "ip daddr @local4 return", "ip6 daddr @local6 return", "udp dport { 53"} {
		if i := strings.Index(s, guard); i < 0 || i > fast {
			t.Fatalf("short-circuited %s", guard)
		}
	}
}
