package engine

import (
	"net-merge/internal/nics"
	"testing"
	"time"
)

func TestKernelDirectionAndLimits(t *testing.T) {
	s := NewScheduler([]nics.Nic{nic("fiber", "192.0.2.1", 1), nic("radio", "192.0.2.2", 1)})
	a := []KernelSample{{Name: "fiber", Live: true, Baseline: [2]float64{20e6, 1e6}, RTT: time.Millisecond * 30}, {Name: "radio", Live: true, Baseline: [2]float64{1e6, 20e6}, RTT: time.Millisecond * 10}}
	out := make([]KernelScore, 2)
	a[0].Rate[0] = 5e6
	s.KernelScores(time.Second, a, out)
	if out[0].Weight <= out[1].Weight || out[0].Game >= out[1].Game {
		t.Fatal(out)
	}
	a[0].Rate = [2]float64{0, 1e6}
	s.KernelScores(time.Second, a, out)
	if out[0].Weight >= out[1].Weight {
		t.Fatal(out)
	}
	a[1].Limit[1] = 200000
	s.KernelScores(time.Second, a, out)
	if out[1].Weight >= out[0].Weight || out[1].Capacity[1] != 20e6 {
		t.Fatal(out)
	}
	a[1].Live = false
	s.KernelScores(time.Second, a, out)
	if out[1].Weight != 0 {
		t.Fatal(out)
	}
}
func TestKernelWithoutCounts(t *testing.T) {
	s := NewScheduler([]nics.Nic{nic("a", "192.0.2.1", 1), nic("b", "192.0.2.2", 1)})
	a := []KernelSample{{Name: "a", Live: true, NoCounts: true, RTT: 10 * time.Millisecond, Baseline: [2]float64{2e6, 2e6}}}
	a = append(a, a[0])
	a[1].Name = "b"
	a[0].Connections = 1000
	out := make([]KernelScore, 2)
	s.KernelScores(0, a, out)
	if out[0].Weight != out[1].Weight || out[1].Weight <= 0 {
		t.Fatal(out)
	}
	a[0].Rate[0] = 1e6
	s.KernelScores(0, a, out)
	if out[0].Weight >= out[1].Weight {
		t.Fatal("load ignored", out)
	}
	a[0].Rate[0], a[0].RTT = 0, 30*time.Millisecond
	s.KernelScores(0, a, out)
	if out[0].Weight >= out[1].Weight || out[0].Game >= out[1].Game {
		t.Fatal("RTT ignored", out)
	}
	a[0].Baseline = [2]float64{8e6, 8e6}
	s.KernelScores(0, a, out)
	if out[0].Weight <= out[1].Weight {
		t.Fatal("bandwidth ignored", out)
	}
}

func BenchmarkKernelScores(b *testing.B) {
	s := NewScheduler([]nics.Nic{nic("a", "192.0.2.1", 1), nic("b", "192.0.2.2", 1)})
	a := []KernelSample{{Name: "a", Live: true, Connections: 20000}, {Name: "b", Live: true, Connections: 12000}}
	out := make([]KernelScore, 2)
	b.ReportAllocs()
	for b.Loop() {
		s.KernelScores(time.Second, a, out)
	}
}
func TestKernelSlowExplicitReference(t *testing.T) {
	s := NewScheduler([]nics.Nic{nic("a", "192.0.2.1", 1)})
	a := []KernelSample{{Name: "a", Live: true, Baseline: [2]float64{2e6, 16e3}, Rate: [2]float64{1e6, 1e6}}}
	out := make([]KernelScore, 1)
	s.KernelScores(time.Second, a, out)
	if out[0].Capacity != a[0].Baseline {
		t.Fatalf("ignored slow explicit reference: %v", out)
	}
	// A missing direction is not a capacity and cannot wipe a prior sample.
	a[0].Baseline = [2]float64{3e6, 0}
	s.KernelScores(0, a, out)
	if out[0].Capacity != ([2]float64{3e6, 16e3}) {
		t.Fatal(out)
	}
}
