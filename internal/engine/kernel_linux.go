package engine

import (
	"math"
	"time"
)

// KernelSample describes one physical uplink. Both IP families share the
// bandwidth, queue and connection budget of the same device.
type KernelSample struct {
	Name        string
	Live        bool
	Rate, Limit [2]float64 // bytes/s
	RTT         time.Duration
	Connections int64
	NoCounts    bool // Per-WAN conntrack marks are unavailable.
	Baseline    [2]float64
}

type KernelScore struct {
	Capacity           [2]float64
	Weight, Game, Load float64
}

// KernelScores uses the desktop scheduler's learner and completion model
// without tracking sockets or running Tick's per-flow accounting pass.
// Pass one sample per slot, in Update order. Slot keys include link identity.
func (s *Scheduler) KernelScores(dt time.Duration, samples []KernelSample, out []KernelScore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(samples) != len(s.slots) || len(out) != len(samples) {
		panic("kernel scheduler: slot count")
	}
	const f = Fam4 // one shared bandwidth model, including IPv6 traffic
	s.auto = true
	for i, sl := range s.slots {
		a := samples[i]
		if a.Name != sl.key {
			panic("kernel scheduler: slot identity")
		}
		sl.state[f] = stateDown
		if a.Live {
			sl.state[f] = stateUp
		}
		sl.rtt[f] = a.RTT
		sl.rateIn[f], sl.rateOut[f] = a.Rate[0], a.Rate[1]
		sl.sampledBusy[f] = max(0, a.Connections)
		sl.busyCount[f] = sl.sampledBusy[f]
		if a.NoCounts {
			sl.busyCount[f], sl.sampledBusy[f] = 0, 0
		} else if a.Rate[0]+a.Rate[1] > 0 && sl.busyCount[f] == 0 {
			sl.busyCount[f] = 1
			sl.sampledBusy[f] = 1
		}
		for d, b := range a.Baseline {
			if b >= minMeasuredPeak {
				sl.bandwidth[f][d] = b
				sl.bandwidthSamples[f][d] = 3
			}
		}
	}
	if dt > 0 {
		s.updateBandwidthLocked(dt.Seconds())
	} else {
		s.reweightBandwidthLocked()
	}
	forecast := s.forecastLocked("", f)
	ready := s.forecastReadyLocked(f, forecast)
	for i, sl := range s.slots {
		a := samples[i]
		v := KernelScore{Capacity: sl.bandwidth[f]}
		if a.Live {
			for d, b := range v.Capacity {
				if limit := a.Limit[d]; limit > 0 && (b == 0 || limit < b) {
					sl.bandwidth[f][d] = limit
				}
				if c := sl.bandwidth[f][d]; c > 0 {
					v.Load = math.Max(v.Load, a.Rate[d]/c)
				}
			}
			busy := math.Sqrt(1 + float64(sl.busy(f)))
			rtt := a.RTT.Seconds()
			if rtt <= 0 {
				rtt = 1
			}
			v.Game = 1 / (rtt * busy)
			v.Weight = sl.weight[f] / (busy * (1 + 10*rtt) * (1 + v.Load))
			if ready && !a.NoCounts {
				if t, ok := s.completionScoreLocked(sl, f, forecast); ok && t > 0 {
					v.Weight = 1 / (t * math.Sqrt(busy))
				}
			}
			sl.bandwidth[f] = v.Capacity
		}
		out[i] = v
	}
}
