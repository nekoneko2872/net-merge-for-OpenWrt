package engine

import (
	"math"
	"time"
)

// Learned bandwidth can survive a restart only while the adapter's address is
// unchanged and the saved cache is recent. Destination/workload history stays in RAM.
type LearnedLink struct {
	Name       string `json:"name"`
	IPv4, IPv6 string
	Updated    time.Time     `json:"updated"`
	Capacity   [2][2]float64 `json:"capacity"`
	Samples    [2][2]uint32  `json:"samples"`
}
type LearnedBandwidth struct {
	Version int           `json:"version"`
	Links   []LearnedLink `json:"links"`
}

func (s *Scheduler) ExportLearning() LearnedBandwidth {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := LearnedBandwidth{Version: 1, Links: []LearnedLink{}}
	for _, sl := range s.slots {
		if sl.present {
			result.Links = append(result.Links, LearnedLink{Name: sl.Name, IPv4: sl.ip(Fam4).String(), IPv6: sl.ip(Fam6).String(), Updated: s.now(), Capacity: sl.bandwidth, Samples: sl.bandwidthSamples})
		}
	}
	return result
}
func (s *Scheduler) ImportLearning(saved LearnedBandwidth) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if saved.Version != 1 {
		return
	}
	for _, entry := range saved.Links {
		age := s.now().Sub(entry.Updated)
		if age < 0 || age > 24*time.Hour {
			continue
		}
		for _, sl := range s.slots {
			if !sl.present || sl.Name != entry.Name {
				continue
			}
			for _, f := range []Family{Fam4, Fam6} {
				address := entry.IPv4
				if f == Fam6 {
					address = entry.IPv6
				}
				if sl.ip(f) == nil || sl.ip(f).String() != address {
					continue
				}
				for d, c := range entry.Capacity[f] {
					if c > 0 && c <= 1e6*bytesPerMbit && !math.IsNaN(c) && !math.IsInf(c, 0) {
						sl.bandwidth[f][d] = c
						sl.bandwidthSamples[f][d] = entry.Samples[f][d]
					}
				}
			}
		}
	}
	s.reweightBandwidthLocked()
}
