package engine

import (
	"math"
	"time"
)

// Hold an observed peak across demand-limited traffic. A low delivered rate
// alone cannot distinguish a slow access link from a slow sender. For a
// passive downward revision require a sustained plateau AND a queue signal;
// ambiguous cases remain lower-confidence until a fresh reference or peak.
func (sl *Slot) observeKernelLink(a KernelSample, dt time.Duration) {
	k := &sl.kernelLearn
	fresh := a.Missed == 0 && a.RTT > 0 && a.RTTAt.After(k.lastProbe) && !a.RTTAt.IsZero()
	// A rolling low-water RTT in two 5-minute blocks. Never compare a fresh
	// observation with a baseline from before a prolonged monitoring gap.
	const window = 5 * time.Minute
	if fresh {
		if k.window.IsZero() || a.RTTAt.Sub(k.window) >= window {
			k.previousMin = k.currentMin
			if a.RTTAt.Sub(k.window) >= 2*window {
				k.previousMin = 0
			}
			k.window, k.currentMin = a.RTTAt, 0
		}
		if k.currentMin == 0 || a.RTT < k.currentMin {
			k.currentMin = a.RTT
		}
	}
	floor := k.currentMin
	if k.previousMin > 0 && (floor == 0 || k.previousMin < floor) {
		floor = k.previousMin
	}
	queued := floor > 0 && a.RTT-floor >= max(15*time.Millisecond, floor/2)
	for d, r := range a.Rate {
		e := &k.direction[d]
		cap := &sl.bandwidth[Fam4][d]
		count := &sl.bandwidthSamples[Fam4][d]
		if validReferenceRate(a.Baseline[d]) {
			continue // an explicit reference supersedes this passive interval
		}
		estimate := *cap
		if r >= minMeasuredPeak && r >= 0.8*estimate {
			if r > *cap {
				if *cap == 0 {
					*cap = r
				} else {
					*cap += (r - *cap) * (-math.Expm1(-dt.Seconds() / 2))
				}
			}
			if *count < 3 {
				(*count)++
			}
			e.stale, e.probes = 0, 0
			continue
		}
		if *cap <= 0 {
			continue
		}
		// Age confidence, not capacity. Near-peak observations can
		// restore confidence, and an explicit reference restores it at once.
		e.stale += dt
		if e.stale >= 15*time.Minute {
			*count = min(*count, 1)
			e.stale = 15 * time.Minute
		}
		other := max(0, a.Rate[1-d])
		// RTT alone cannot identify which direction is queueing; decline to
		// infer a reduced ceiling during mixed traffic or heavy reverse load.
		otherCap := sl.bandwidth[Fam4][1-d]
		dominant := other <= max(float64(minMeasuredPeak), r*0.1) && (otherCap <= 0 || other < .5*otherCap)
		if r < minMeasuredPeak || !dominant || a.Missed > 0 || !queued {
			e.probes = 0
			continue
		}
		if fresh && (e.probes == 0 || a.RTTAt.Sub(k.lastProbe) > 2*time.Minute) {
			e.peak, e.since, e.probes = r, a.RTTAt, 0
		}
		e.peak = max(e.peak, r)
		if !fresh {
			continue
		}
		e.probes++
		if e.probes >= 3 && a.RTTAt.Sub(e.since) >= 8*time.Second {
			// Lower gradually toward the highest rate in the qualifying
			// interval, not the latest sample (which may be a short lull).
			*cap = min(*cap, .5*(*cap+e.peak))
			*count = 3
			e.probes, e.stale = 0, 0
		}
	}
	if fresh {
		k.lastProbe = a.RTTAt
	}
}
