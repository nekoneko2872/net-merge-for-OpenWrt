package engine

import (
	"math"
	"time"
)

// Learned bandwidth can survive a restart while the saved cache is recent.
// By default the address must match. An explicit profile also permits reuse
// after DHCP or tethering changes the address. Workload history stays in RAM.
type LearnedLink struct {
	Name       string `json:"name"`
	Profile    string `json:"profile,omitempty"`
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
			result.Links = append(result.Links, LearnedLink{Name: sl.Name, Profile: sl.learnProfile, IPv4: sl.ip(Fam4).String(), IPv6: sl.ip(Fam6).String(), Updated: s.now(), Capacity: sl.bandwidth, Samples: sl.bandwidthSamples})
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
			if !sl.present {
				continue
			}
			sameProfile := sl.learnProfile != "" && sl.learnProfile == entry.Profile
			if !sameProfile && (sl.Name != entry.Name || entry.Profile != "") {
				continue
			}
			for _, f := range []Family{Fam4, Fam6} {
				address := entry.IPv4
				if f == Fam6 {
					address = entry.IPv6
				}
				sameAddress := sl.ip(f) != nil && sl.ip(f).String() == address
				if !sameAddress && !sameProfile {
					continue
				}
				for d, c := range entry.Capacity[f] {
					if c > 0 && c <= 1e6*bytesPerMbit && !math.IsNaN(c) && !math.IsInf(c, 0) {
						sl.bandwidth[f][d] = c
						samples := entry.Samples[f][d]
						if !sameAddress {
							samples = min(samples, 1)
						}
						sl.bandwidthSamples[f][d] = samples
					}
				}
			}
		}
	}
	s.reweightBandwidthLocked()
}
