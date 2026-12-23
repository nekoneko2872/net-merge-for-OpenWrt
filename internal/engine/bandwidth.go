package engine

import (
	"math"
	"time"
)

// TCP is bidirectional, so its eventual direction isn't known before it sends data.
// New flows follow the direction currently carrying most payload traffic. Existing
// connections stay pinned; they cannot be migrated when a benchmark changes phases.
type TrafficDirection int

const (
	TrafficMixed TrafficDirection = iota
	TrafficDownload
	TrafficUpload
)

func (d TrafficDirection) String() string {
	switch d {
	case TrafficDownload:
		return "download"
	case TrafficUpload:
		return "upload"
	}
	return "mixed"
}

func (s *Scheduler) bandwidthEligibleLocked(sl *Slot, f Family) bool {
	p := s.policies[sl.key]
	return sl.present && sl.ip(f) != nil && p.Mode != "excluded" && !p.Blocked && sl.state[f] != stateDown && !s.now().Before(sl.downUntil[f])
}

func (s *Scheduler) capacityLocked(sl *Slot, f Family, d int) float64 {
	capacity := sl.bandwidth[f][d]
	p := s.policies[sl.key]
	hint := p.DownloadMbps
	if d == 1 {
		hint = p.UploadMbps
	}
	if hint > 0 {
		capacity = hint * bytesPerMbit
	}
	if limit := sl.limitMbps(); limit > 0 && capacity > 0 {
		capacity = math.Min(capacity, limit*bytesPerMbit)
	}
	return capacity
}

// Record samples for one family without deriving desktop per-flow weights.
// The kernel backend observes one physical uplink across both IP families.
func (s *Scheduler) observeRatesLocked(f Family, sec float64) {
	var totalDown, totalUp float64
	for _, sl := range s.slots {
		if s.bandwidthEligibleLocked(sl, f) {
			totalDown += sl.rateIn[f]
			totalUp += sl.rateOut[f]
		}
		for d, r := range []float64{sl.rateIn[f], sl.rateOut[f]} {
			estimate := sl.bandwidth[f][d]
			if r < minMeasuredPeak || r < 0.05*estimate {
				continue
			}
			if sl.bandwidthSamples[f][d] < math.MaxUint32 {
				sl.bandwidthSamples[f][d]++
			}
			if estimate == 0 {
				sl.bandwidth[f][d] = r
				continue
			}
			tau := 2.0
			if r < estimate {
				tau = 30
			}
			sl.bandwidth[f][d] += (r - estimate) * (1 - math.Exp(-sec/tau))
		}
	}
	if totalDown+totalUp >= minMeasuredPeak {
		s.directionIdle[f] = 0
		switch {
		case totalDown > 2*totalUp:
			s.phase[f] = TrafficDownload
		case totalUp > 2*totalDown:
			s.phase[f] = TrafficUpload
		default:
			s.phase[f] = TrafficMixed
		}
	} else {
		s.directionIdle[f] += time.Duration(sec * float64(time.Second))
		if s.directionIdle[f] >= 3*time.Second {
			s.phase[f] = TrafficMixed
		}
	}
}

func (s *Scheduler) updateBandwidthLocked(sec float64) {
	for _, f := range []Family{Fam4, Fam6} {
		s.observeRatesLocked(f, sec)
		// Preserve the bounded recovery of old pessimistic samples, independently per
		// direction. Manual reference capacities aren't modified by this estimator.
		for d := 0; d < 2; d++ {
			best := 0.0
			for _, sl := range s.slots {
				if s.bandwidthEligibleLocked(sl, f) {
					best = math.Max(best, sl.bandwidth[f][d])
				}
			}
			for _, sl := range s.slots {
				r := sl.rateIn[f]
				if d == 1 {
					r = sl.rateOut[f]
				}
				if s.bandwidthEligibleLocked(sl, f) && r < minMeasuredPeak && sl.bandwidth[f][d] > 0 {
					old := sl.bandwidth[f][d]
					sl.bandwidth[f][d] = math.Min(old*math.Pow(1.03, sec), math.Max(old, 0.5*best))
				}
			}
		}
	}
	s.reweightBandwidthLocked()
}

func (s *Scheduler) reweightBandwidthLocked() {
	if !s.auto {
		return
	}
	for _, f := range []Family{Fam4, Fam6} {
		for _, direction := range []TrafficDirection{TrafficMixed, TrafficDownload, TrafficUpload} {
			best := 0.0
			measured := true
			live := 0
			capacity := func(sl *Slot) float64 {
				down, up := s.capacityLocked(sl, f, 0), s.capacityLocked(sl, f, 1)
				switch direction {
				case TrafficDownload:
					return down
				case TrafficUpload:
					return up
				}
				return math.Max(down, up)
			}
			for _, sl := range s.slots {
				if s.bandwidthEligibleLocked(sl, f) {
					c := capacity(sl)
					best = math.Max(best, c)
					live++
					if c < minMeasuredPeak {
						measured = false
					}
				}
			}
			for _, sl := range s.slots {
				if !s.bandwidthEligibleLocked(sl, f) {
					sl.directionWeight[f][direction] = 0
					continue
				}
				weight := 1.0
				if measured && live > 1 && best > 0 {
					weight = math.Max(0.001, capacity(sl)/best)
				}
				sl.directionWeight[f][direction] = weight
			}
		}
		for _, sl := range s.slots {
			if sl.directionWeight[f][s.phase[f]] > 0 {
				sl.weight[f] = sl.directionWeight[f][s.phase[f]]
			}
		}
	}
}

// ResetLearning retains manual capacities and existing connections.
func (s *Scheduler) ResetLearning() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sl := range s.slots {
		sl.kernelLearn = kernelLearning{}
		sl.peak = [2]float64{}
		sl.bandwidth = [2][2]float64{}
		sl.bandwidthSamples = [2][2]uint32{}
		sl.weight = [2]float64{1, 1}
	}
	s.phase = [2]TrafficDirection{}
	s.kernelGameWinner, s.kernelDownFraction = nil, 0
	s.directionIdle = [2]time.Duration{}
	s.history = nil
	s.historyKeys = [workloadHistoryLimit]string{}
	s.historyNext = 0
	s.reweightBandwidthLocked()
}
