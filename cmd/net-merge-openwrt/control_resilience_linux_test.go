package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"net-merge/internal/engine"
)

// Exercise the actual scheduler, asynchronous probe and result application.
func TestAlternateRecoversAfterMissCounterSaturates(t *testing.T) {
	var ps probeSet
	defer func() { ps.stop(); ps.workers.Wait() }()
	l := &Link{Policy: Policy{ID: 1}}
	l.Paths[0] = Path{Index: 1}
	cfg := Config{Interval: 5, Misses: 3, Probe: "main", Alternate: "alt"}
	topo := Topology{Links: []*Link{l}}
	for i := 0; i < 20; i++ {
		// Skip sleeping through the exponential dead-link backoff.
		l.Health[0].Next = time.Time{}
		respond := i >= 16
		ps.schedule(t.Context(), cfg, topo, func(_ context.Context, _ Path, _ uint32, name string) bool {
			return respond && name == "alt"
		})
		r := receiveProbe(t, &ps)
		ps.apply(r, cfg)
		if i == 15 && l.Health[0].Missed != 16 {
			t.Fatal("miss counter did not saturate")
		}
		if l.Health[0].Live {
			if i != 17 || l.Health[0].alternateNext || l.Health[0].Missed != 0 {
				t.Fatal("unexpected recovery", i, l.Health[0])
			}
			return
		}
	}
	t.Fatal("alternate was not tried after prolonged outage")
}

func TestFailedStatusWriteDoesNotFailControlTick(t *testing.T) {
	var calls int
	d := Controller{sched: engine.NewScheduler(nil), refresh: time.Now().Add(time.Hour)}
	d.statusWriter = func(_ string, _ []byte) error { calls++; return errors.New("full tmpfs") }
	if err := d.fw.install(d.c, d.topo, "", choices(d.c, d.topo), func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := d.step(t.Context()); err != nil {
			t.Fatal("non-forwarding error reached routing backoff:", err)
		}
	}
	if calls != 1 || len(d.log) == 0 || !strings.Contains(d.log[len(d.log)-1], "full tmpfs") || d.fw.body == "" {
		t.Fatal(calls, d.log)
	}
	d.nextStatusTry = time.Now().Add(-time.Second)
	d.statusWriter = func(_ string, _ []byte) error { calls++; return nil }
	if err := d.step(t.Context()); err != nil || calls != 2 || !d.nextStatusTry.IsZero() {
		t.Fatal(err, calls, d.nextStatusTry)
	}
}

func TestIdleLearningExportCadence(t *testing.T) {
	d := Controller{}
	at := time.Unix(1800000000, 0)
	n := 0
	for tick := 0; tick < 30; tick++ {
		if d.learningCheckDue(at.Add(time.Duration(tick) * 2 * time.Second)) {
			n++
		}
	}
	if n != 1 || !d.learningCheckDue(at.Add(time.Minute)) {
		t.Fatal("idle cadence", n)
	}
	d.write = at.Add(time.Minute)
	if d.learningCheckDue(d.write.Add(6*time.Hour-time.Second)) || !d.learningCheckDue(d.write.Add(6*time.Hour)) {
		t.Fatal("flash cooldown changed")
	}
}
