package engine

import (
	"math"
	"testing"
	"time"

	"net-merge/internal/nics"
)

func kernelFixture() (*Scheduler, []KernelSample, []KernelScore) {
	s := NewScheduler([]nics.Nic{nic("fixed", "192.0.2.1", 1), nic("mobile", "192.0.2.2", 1)})
	samples := []KernelSample{
		{Name: "fixed", Live: true, RTT: 20 * time.Millisecond, Priority: 1, Baseline: [2]float64{10e6, 10e6}},
		{Name: "mobile", Live: true, RTT: 20 * time.Millisecond, Priority: 1, Baseline: [2]float64{10e6, 10e6}},
	}
	return s, samples, make([]KernelScore, len(samples))
}

func TestKernelGameIgnoresIdleConnections(t *testing.T) {
	s, a, o := kernelFixture()
	a[1].RTT = 30 * time.Millisecond
	s.KernelScores(2*time.Second, a, o)
	original := o[0]
	a[0].Connections = 30_000
	s.KernelScores(2*time.Second, a, o)
	if o[0].Game <= o[1].Game || o[0].Weight != original.Weight || o[0].Game != original.Game {
		t.Fatalf("idle sockets penalize healthy link: %+v", o)
	}
	for _, impairment := range []string{"jitter", "misses"} {
		a[0].Jitter, a[0].Missed = 0, 0
		if impairment == "jitter" {
			a[0].Jitter = 16 * time.Millisecond
		} else {
			a[0].Missed = 1
		}
		s.KernelScores(0, a, o)
		if o[0].Game >= o[1].Game {
			t.Fatalf("ignoring %s: %+v", impairment, o)
		}
	}
}

func TestKernelHysteresisAndFailover(t *testing.T) {
	s, a, o := kernelFixture()
	a[1].RTT = 24 * time.Millisecond
	s.KernelScores(0, a, o)
	a[1].RTT = 19 * time.Millisecond
	for range 3 {
		s.KernelScores(0, a, o)
		if o[0].Game <= o[1].Game {
			t.Fatalf("flapped on minor RTT change: %+v", o)
		}
	}
	// A different preferred priority bypasses hysteresis even when the
	// former winner would win on raw RTT.
	a[1].Priority = 0
	a[1].RTT = 30 * time.Millisecond
	s.KernelScores(0, a, o)
	if s.kernelGameWinner != s.slots[1] {
		t.Fatal("ignored priority change")
	}
	a[1].Priority = 1
	a[1].RTT = 16 * time.Millisecond
	s.KernelScores(0, a, o)
	if o[0].Game >= o[1].Game {
		t.Fatal("ignored clear RTT win")
	}
	a[1].Live = false
	s.KernelScores(0, a, o)
	if o[1].Game != 0 || o[1].Weight != 0 || s.kernelGameWinner != s.slots[0] {
		t.Fatal("stuck on down path", o)
	}
}

func TestKernelDirectionalHeadroomPhaseAndFreeze(t *testing.T) {
	for _, missing := range []bool{false, true} {
		s, a, o := kernelFixture()
		// 95% download demand elsewhere; filling a link's far smaller
		// uplink doesn't make its downlink equally congested.
		a[0].Baseline, a[1].Baseline = [2]float64{40e6, 1e6}, [2]float64{12e6, 10e6}
		a[0].Rate, a[1].Rate = [2]float64{10e6, 1e6}, [2]float64{9.5e6, 0}
		a[0].NoCounts, a[1].NoCounts = missing, missing
		s.KernelScores(2*time.Second, a, o)
		if o[0].Weight <= o[1].Weight {
			t.Fatal("good downstream headroom overlooked", missing, o)
		}
		frac := s.kernelDownFraction
		a[1].Rate = [2]float64{0, 15e6}
		s.KernelScores(0, a, o)
		if s.kernelDownFraction != frac {
			t.Fatal("event/measurement changed workload mix")
		}
		a[0].Rate, a[1].Rate = [2]float64{0, 1e6}, [2]float64{0, 1e6}
		s.KernelScores(time.Second, a, o)
		if o[0].Weight >= o[1].Weight {
			t.Fatal("ignored directional reversal", missing, o)
		}
		a[0].Rate, a[1].Rate = [2]float64{}, [2]float64{}
		s.KernelScores(4*time.Second, a, o)
		if s.kernelDownFraction != .5 {
			t.Fatal("idle direction failed to reset")
		}
	}
}

func TestKernelColdStartLimitsDoNotPoisonLearning(t *testing.T) {
	s, a, o := kernelFixture()
	a[0].Baseline, a[1].Baseline = [2]float64{}, [2]float64{}
	a[1].Limit[0] = 100_000
	s.KernelScores(0, a, o)
	if !(o[0].Weight > o[1].Weight && o[1].Weight > 0) || o[1].Capacity[0] != 0 {
		t.Fatal(o)
	}
	a[0].Baseline = [2]float64{8e6, 1e6}
	a[1].Limit = [2]float64{}
	s.KernelScores(0, a, o)
	if math.Abs(o[0].Weight-o[1].Weight) > 1e-10 || o[1].Capacity != [2]float64{} {
		t.Fatal("unmeasured link cannot explore without publishing a made-up capacity", o)
	}
}
