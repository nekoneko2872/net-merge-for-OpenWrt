package engine

import (
	"math"
	"testing"
	"time"
)

func replayLearning(t *testing.T, dir int, rate float64, rtt time.Duration, repeatProbe, reverseLoad bool) (*Scheduler, []KernelSample, []KernelScore) {
	t.Helper()
	s, a, out := kernelFixture()
	start := time.Unix(10000, 0)
	a[0].Baseline = [2]float64{100 * bytesPerMbit, 100 * bytesPerMbit}
	a[0].RTTAt = start
	s.KernelScores(2*time.Second, a, out)
	a[0].Baseline = [2]float64{}
	a[0].Rate[dir] = rate * bytesPerMbit
	if reverseLoad {
		a[0].Rate[1-dir] = 2 * bytesPerMbit
	}
	a[0].RTT = rtt
	for i := 1; i <= 60; i++ {
		if i == 1 || !repeatProbe && i%3 == 0 {
			a[0].RTTAt = start.Add(time.Duration(i) * 2 * time.Second)
		}
		s.KernelScores(2*time.Second, a, out)
	}
	return s, a, out
}

func TestKernelLearningSeparatesDemandFromCapacity(t *testing.T) {
	for d := range 2 {
		_, _, out := replayLearning(t, d, 10, 20*time.Millisecond, false, false)
		if got := out[0].Capacity[d] / bytesPerMbit; got != 100 {
			t.Fatalf("paced traffic changed capacity to %g Mbps", got)
		}
		_, _, out = replayLearning(t, d, 4, 80*time.Millisecond, false, false)
		got := out[0].Capacity[d] / bytesPerMbit
		t.Logf("direction %d: 100 Mbps reference; 120s of 4 Mbps + repeat confirmed queue: %.2f Mbps estimate", d, got)
		if got < 4 || got > 7 || out[0].Capacity[1-d] != 100*bytesPerMbit {
			t.Fatalf("did not track impaired direction: %+v", out[0])
		}
	}
}

func TestKernelLearningRejectsAmbiguousPressure(t *testing.T) {
	for _, tc := range []struct {
		rtt               time.Duration
		repeated, reverse bool
	}{
		{20 * time.Millisecond, false, false}, // no independent indication of saturation
		{80 * time.Millisecond, true, false},  // one delayed successful probe
		{80 * time.Millisecond, false, true},  // either direction could be responsible
	} {
		_, _, out := replayLearning(t, 0, 4, tc.rtt, tc.repeated, tc.reverse)
		if got := out[0].Capacity[0] / bytesPerMbit; got != 100 {
			t.Fatalf("ambiguous sample %+v changed bound to %g", tc, got)
		}
	}
}

func TestKernelLearningAgeAndRenewal(t *testing.T) {
	s, a, out := replayLearning(t, 0, 4, 20*time.Millisecond, false, false)
	for range 460 {
		s.KernelScores(2*time.Second, a, out)
	}
	if sl := s.slots[0]; sl.bandwidthSamples[Fam4][0] != 1 || out[0].Capacity[0] != 100*bytesPerMbit {
		t.Fatal("stale capacity should be visible, but low confidence", out)
	}
	a[0].Baseline[0] = 4 * bytesPerMbit
	s.KernelScores(0, a, out)
	if out[0].Capacity[0] != 4*bytesPerMbit || s.slots[0].bandwidthSamples[Fam4][0] != 3 {
		t.Fatal("fresh reference must override stale estimate", out)
	}
	a[0].Baseline = [2]float64{}
	a[0].Rate[0] = 100 * bytesPerMbit
	s.KernelScores(0, a, out)
	if out[0].Capacity[0] != 4*bytesPerMbit {
		t.Fatal("event-based rescore learned from a stale sample")
	}
	for range 8 {
		s.KernelScores(2*time.Second, a, out)
	}
	if math.Abs(out[0].Capacity[0]/bytesPerMbit-100) > 1 {
		t.Fatal("recovered bandwidth did not rise quickly", out)
	}
}
