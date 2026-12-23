package main

import (
	"context"
	"testing"
	"time"
)

// Replay the default blackhole: outage just after a healthy probe at t=0,
// 1.5s dial timeouts, no hotplug. Drive the actual single-owner scheduler
// via the deadlines it returns, not via sleeps or the two-second sampler.
func TestProbeDeadlineBlackholeAndRecovery(t *testing.T) {
	var ps probeSet
	defer func() { ps.stop(); ps.workers.Wait() }()
	cfg := Config{Interval: 5, Misses: 3, Probe: "1.1.1.1:443", Alternate: "8.8.8.8:443"}
	link := &Link{Policy: Policy{ID: 1}}
	link.Paths[0] = Path{Index: 1}
	topo := Topology{Links: []*Link{link}}
	base := time.Unix(1000, 0)
	link.Health[0] = Health{Live: true, Last: base, Next: base.Add(5 * time.Second)}
	at := base
	names := make(chan string, 1)
	ok := false
	probe := func(_ context.Context, _ Path, _ uint32, target string) bool { names <- target; return ok }
	runProbe := func(latency time.Duration) (bool, string) {
		t.Helper()
		when := ps.scheduleAt(t.Context(), cfg, topo, probe, at)
		if !when.After(at) {
			t.Fatalf("no future deadline at %v: %v", at, when)
		}
		if next := ps.scheduleAt(t.Context(), cfg, topo, probe, when); !next.IsZero() {
			t.Fatalf("outstanding probe cannot supply a timer: %v", next)
		}
		r := receiveProbe(t, &ps)
		r.start, r.end = when, when.Add(latency)
		at = r.end
		return ps.apply(r, cfg), <-names
	}
	for i, want := range []string{cfg.Probe, cfg.Alternate, cfg.Probe} {
		change, name := runProbe(1500 * time.Millisecond)
		if change != (i == 2) || name != want || link.Health[0].Missed != i+1 {
			t.Fatalf("miss %d: change=%v, target=%s, health=%+v", i+1, change, name, link.Health[0])
		}
	}
	if elapsed := at.Sub(base); elapsed != 13250*time.Millisecond || link.Health[0].Live {
		t.Fatalf("default withdrawal at %v, health=%+v", elapsed, link.Health[0])
	}
	for range 20 {
		change, _ := runProbe(1500 * time.Millisecond)
		if change {
			t.Fatal("unchanged outage affected forwarding")
		}
	}
	start := at.Add(-1500 * time.Millisecond)
	if got := link.Health[0].Next.Sub(start); got != 10*time.Second {
		t.Fatal("recovery poll interval", got)
	}
	ok = true
	if changed, _ := runProbe(35 * time.Millisecond); !changed || !link.Health[0].Live || link.Health[0].Missed != 0 {
		t.Fatal("first successful recovery check did not restore forwarding")
	}
}

func TestEarlyProbeOnlyForIndependentConfiguredIPv4(t *testing.T) {
	for _, tc := range []struct {
		name          string
		alt, override string
		f             int
		wantEarly     bool
	}{
		{"distinct", "8.8.8.8:443", "", 0, true},
		{"same IP other port", "1.1.1.1:53", "", 0, false},
		{"malformed", "not:a:target", "", 0, false},
		{"WAN override", "8.8.8.8:443", "9.9.9.9:443", 0, false},
		{"IPv6 single target", "8.8.8.8:443", "", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ps probeSet
			l := &Link{Policy: Policy{ID: 1, Probe: tc.override}}
			h := &l.Health[tc.f]
			base := time.Unix(1000, 0)
			*h = Health{Live: true, Last: base}
			cfg := Config{Interval: 5, Misses: 3, Probe: "1.1.1.1:443", Alternate: tc.alt, Probe6: "[2606:4700:4700::1111]:443"}
			apply := func(start time.Time, ok bool) bool {
				j := &probeJob{link: l, family: tc.f, cancel: func() {}}
				ps.pending[1][tc.f] = j
				return ps.apply(probeResult{job: j, start: start, end: start.Add(time.Millisecond), ok: ok}, cfg)
			}
			start := base.Add(5 * time.Second)
			if apply(start, false) || !h.Live || h.Missed != 1 {
				t.Fatal("one failed sample withdrew a healthy link")
			}
			want := start.Add(5 * time.Second)
			if tc.wantEarly {
				want = start.Add(251 * time.Millisecond)
			}
			if !h.Next.Equal(want) {
				t.Fatalf("next %v want %v", h.Next, want)
			}
			if apply(h.Next, true) || !h.Live || h.Missed != 0 {
				t.Fatal("successful confirmation must preserve eligibility")
			}
		})
	}
}
