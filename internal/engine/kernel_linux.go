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
	Rate, Limit [2]float64    // bytes/s
	RTT, Jitter time.Duration // Handshake RTT and smoothed change between successful probes.
	RTTAt       time.Time     // last successful probe; repeated readings are not independent evidence
	Missed      int           // Consecutive failed probes; not a packet-loss percentage.
	Priority    int           // Lower tiers are preferred by the controller.
	Connections int64
	NoCounts    bool // Per-WAN conntrack marks are unavailable.
	Baseline    [2]float64
}

type KernelScore struct {
	Capacity           [2]float64
	Weight, Game, Load float64
}

// A complete timed reference is evidence even below the passive activity floor.
// Keep the same finite upper bound used when importing learned capacities.
func validReferenceRate(b float64) bool { return b > 0 && b <= 1e6*bytesPerMbit }

// KernelScores uses the shared rate learner and estimates directional headroom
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
		for d, b := range a.Baseline {
			if validReferenceRate(b) {
				sl.bandwidth[f][d] = b
				sl.bandwidthSamples[f][d] = 3
				sl.kernelLearn.direction[d].stale = 0
				sl.kernelLearn.direction[d].probes = 0
			}
		}
		if !a.Live {
			sl.kernelLearn = kernelLearning{}
		} else if dt > 0 {
			sl.observeKernelLink(a, dt)
		}
	}
	// At cold start, compare in the same units even with missing conntrack
	// counts or only one learned direction. Use peers as a provisional
	// estimate, never as a learned sample or displayed capacity.
	var sum, rates [2]float64
	var n [2]int
	for i, sl := range s.slots {
		if !samples[i].Live {
			continue
		}
		for d, b := range sl.bandwidth[f] {
			rates[d] += max(0, samples[i].Rate[d])
			if b > 0 && sl.bandwidthSamples[f][d] >= 3 {
				sum[d] += b
				n[d]++
			}
		}
	}
	var prior [2]float64
	for d := range prior {
		prior[d] = 1 << 20 // neutral 1 MiB/s prior if no WAN is learned
		if n[d] > 0 {
			prior[d] = sum[d] / float64(n[d])
		}
	}
	// No pretense of knowing the direction of a new connection. In a
	// strongly one-way phase keep a small allowance for reverse traffic;
	// during mixed/idle phases give both directions equal importance.
	// Track the actual mix of recently transferred bytes, rather than
	// flipping abruptly to one direction at a ratio threshold. Fast
	// health events and reference runs (dt=0) aren't new traffic samples.
	if dt > 0 {
		if total := rates[0] + rates[1]; total >= minMeasuredPeak {
			s.directionIdle[f] = 0
			s.kernelDownFraction = max(.05, min(.95, rates[0]/total))
		} else {
			s.directionIdle[f] += dt
			if s.directionIdle[f] >= 3*time.Second {
				s.kernelDownFraction = .5
			}
		}
	}
	down := s.kernelDownFraction
	if down == 0 {
		down = .5
	}
	best, prev := -1, -1
	for i, sl := range s.slots {
		a := samples[i]
		v := KernelScore{Capacity: sl.bandwidth[f]}
		if a.Live {
			var seconds float64
			for d, learned := range v.Capacity {
				b := learned
				if k := sl.bandwidthSamples[f][d]; k < 3 || b <= 0 {
					b = prior[d]
					if learned > 0 && k > 0 {
						b += (learned - b) * float64(k) / 3
					}
				}
				if limit := a.Limit[d]; limit > 0 {
					b = min(b, limit)
				}
				rate := max(0, a.Rate[d])
				// Only display load against an actual estimate/configured cap.
				if learned > 0 || a.Limit[d] > 0 {
					actual := learned
					if lim := a.Limit[d]; lim > 0 && (actual == 0 || lim < actual) {
						actual = lim
					}
					v.Load = max(v.Load, rate/actual)
				}
				// Available bytes/s, with a fair-share floor for a new
				// transfer on a saturated TCP link. Count influences the
				// floor only: idle conntrack entries aren't queued work.
				peers := int64(1)
				if !a.NoCounts {
					peers = max(1, min(8, a.Connections))
				}
				headroom := max(b-rate, b/float64(1+peers))
				fraction := down
				if d == 1 {
					fraction = 1 - down
				}
				seconds += defaultWorkloadBytes * fraction / headroom
			}
			rtt := a.RTT.Seconds()
			if rtt <= 0 {
				rtt = 1
			}
			// Keep probe latency bounded in throughput mode, not in game
			// mode. Use jitter and recent misses instead of socket count.
			v.Weight = 1 / (seconds + min(.05, rtt))
			gameDelay := rtt + 2*max(0, a.Jitter.Seconds())
			v.Game = 1 / (gameDelay * (1 + float64(min(4, max(0, a.Missed)))))
			if best < 0 || a.Priority < samples[best].Priority ||
				a.Priority == samples[best].Priority && v.Game > out[best].Game {
				best = i
			}
			if sl == s.kernelGameWinner {
				prev = i
			}
		}
		out[i] = v
	}
	// Do not flip new game flows back and forth on near-equal probe
	// results. Dead links/newly available better priority tiers bypass
	// stickiness immediately. The existing nft picker compares Game.
	s.kernelGameWinner = nil
	if best >= 0 {
		if prev >= 0 && prev != best && samples[prev].Priority == samples[best].Priority &&
			out[prev].Game*1.10 >= out[best].Game {
			out[prev].Game = math.Nextafter(out[best].Game, math.Inf(1))
			best = prev
		}
		s.kernelGameWinner = s.slots[best]
	}
}
