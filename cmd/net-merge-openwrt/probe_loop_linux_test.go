package main

import (
	"context"
	"testing"
	"time"
)

func receiveProbe(t *testing.T, ps *probeSet) probeResult {
	t.Helper()
	select {
	case result := <-ps.done:
		return result
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for probe")
		return probeResult{}
	}
}

func TestProbeIndependentWANsAndNoDuplicate(t *testing.T) {
	ps := &probeSet{}
	defer func() { ps.stop(); ps.workers.Wait() }()
	ctx := t.Context()
	fast, slow := &Link{Policy: Policy{ID: 1}}, &Link{Policy: Policy{ID: 2}}
	fast.Paths[0], slow.Paths[0] = Path{Index: 1}, Path{Index: 2}
	topo := Topology{Links: []*Link{fast, slow}}
	c := Config{Interval: 5, Misses: 3}
	started := make(chan int, 4)
	probe := func(ctx context.Context, p Path, _ uint32, _ string) bool {
		started <- p.Index
		if p.Index == 2 {
			<-ctx.Done()
			return false
		}
		return true
	}
	ps.schedule(ctx, c, topo, probe)
	r := receiveProbe(t, ps)
	if r.job.link != fast || !ps.apply(r, c) || !fast.Health[0].Live || slow.Health[0].Live {
		t.Fatal("fast path blocked/ignored")
	}
	if ps.pending[2][0] == nil {
		t.Fatal("slow probe disappeared")
	}
	ps.schedule(ctx, c, topo, probe)
	seen := map[int]bool{}
	for i := 0; i < 2; i++ {
		select {
		case n := <-started:
			if seen[n] {
				t.Fatal("duplicate probe", n)
			}
			seen[n] = true
		case <-time.After(time.Second):
			t.Fatal("missing probe")
		}
	}
	if len(seen) != 2 || ps.apply(r, c) {
		t.Fatal("duplicate completion accepted")
	}
}

func TestProbeStaleReplacementRemovalAndStop(t *testing.T) {
	ps := &probeSet{}
	defer func() { ps.stop(); ps.workers.Wait() }()
	link := func() *Link {
		l := &Link{Policy: Policy{ID: 1}, Key: "same key"}
		l.Paths[0] = Path{Index: 3}
		return l
	}
	held := func(ctx context.Context, _ Path, _ uint32, _ string) bool { <-ctx.Done(); return true }
	c := Config{Interval: 2, Misses: 1}
	old, replacement := link(), link()
	one := func(l *Link) Topology { return Topology{Links: []*Link{l}} }
	ps.schedule(t.Context(), c, one(old), held)
	job1 := ps.pending[1][0]
	ps.schedule(t.Context(), c, one(replacement), held)
	job2 := ps.pending[1][0]
	stale := func(j *probeJob) probeResult {
		return probeResult{job: j, start: time.Now().Add(-time.Millisecond), end: time.Now(), ok: true}
	}
	if job1 == job2 || ps.apply(stale(job1), c) || old.Health[0].Live || replacement.Health[0].Live {
		t.Fatal("old-generation result mutated topology")
	}
	// In-place counter loss before a fresh netifd snapshot.
	replacement.Paths[0] = Path{}
	ps.schedule(t.Context(), c, one(replacement), held)
	if ps.apply(stale(job2), c) || ps.pending[1][0] != nil {
		t.Fatal("withdrawn generation accepted")
	}
	replacement.Paths[0] = Path{Index: 7}
	ps.schedule(t.Context(), c, one(replacement), held)
	job3 := ps.pending[1][0]
	ps.stop()
	if ps.apply(stale(job3), c) {
		t.Fatal("completion after cleanup applied")
	}
}

func TestProbeHealthUsesCompletedSamples(t *testing.T) {
	ps := &probeSet{}
	l := &Link{Policy: Policy{ID: 1}}
	c := Config{Interval: 5, Misses: 2}
	start := time.Unix(1000, 0)
	apply := func(ok bool, raw time.Duration) bool {
		j := &probeJob{link: l, cancel: func() {}}
		ps.pending[1][0] = j
		r := probeResult{job: j, start: start, end: start.Add(raw), ok: ok}
		start = start.Add(5 * time.Second)
		return ps.apply(r, c)
	}
	if !apply(true, 10*time.Millisecond) || apply(true, 18*time.Millisecond) {
		t.Fatal("eligibility changed incorrectly")
	}
	h := &l.Health[0]
	if h.Jitter != 2*time.Millisecond || h.RTT != 12*time.Millisecond {
		t.Fatal(h)
	}
	if apply(false, time.Second) || !h.Live || h.Missed != 1 {
		t.Fatal("isolated miss must not withdraw link")
	}
	if !apply(false, time.Second) || h.Live || h.Jitter != 0 || h.LastRawRTT != 0 || h.RTT != 0 {
		t.Fatal("no withdrawal or stale history")
	}
	if apply(false, time.Second) || h.Next != start.Add(5*time.Second) {
		t.Fatal("no backoff", h.Next, start)
	}
	if !apply(true, 80*time.Millisecond) || h.Jitter != 0 || h.RTT != 80*time.Millisecond {
		t.Fatal("recovery inherited jitter")
	}
}

func TestProbeAlternateFamilyAndPeriodicReconcile(t *testing.T) {
	ps := &probeSet{}
	defer func() { ps.stop(); ps.workers.Wait() }()
	l := &Link{Policy: Policy{ID: 1}}
	l.Paths[0] = Path{Index: 2}
	l.Paths[1] = Path{Index: 2}
	topo := Topology{Links: []*Link{l}}
	l.Health[0].Missed, l.Health[0].alternateNext = 1, true
	c := Config{Probe: "default", Alternate: "alt", Probe6: "v6", Interval: 5, Misses: 3}
	names := make(chan string, 2)
	ps.schedule(t.Context(), c, topo, func(_ context.Context, _ Path, _ uint32, target string) bool { names <- target; return true })
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		ps.apply(receiveProbe(t, ps), c)
		seen[<-names] = true
	}
	if !seen["v6"] || !seen["alt"] {
		t.Fatal(seen)
	}
	if reconcileInterval(topo) != 30*time.Second {
		t.Fatal("steady-state reconcile period")
	}
	l.Paths = [2]Path{}
	if reconcileInterval(topo) != 6*time.Second {
		t.Fatal("missing WAN recovery check")
	}
}
