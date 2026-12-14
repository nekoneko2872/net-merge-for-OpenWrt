package engine

import (
	"math"
	"strings"
)

const workloadHistoryLimit = 4096
const defaultWorkloadBytes = 4 << 20

type workloadHistory struct {
	Bytes, DownloadFraction float64
	Samples                 uint32
}
type workloadForecast struct{ Bytes, DownloadFraction float64 }

func workloadKey(protocol, address string) string { return protocol + "|" + strings.ToLower(address) }

func (a *flowActivity) record(down bool, n int) {
	if n <= 0 {
		return
	}
	a.bytes.Add(int64(n))
	if down {
		a.received.Add(int64(n))
	} else {
		a.sent.Add(int64(n))
	}
}

func (s *Scheduler) learnWorkloadLocked(a *flowActivity) {
	if a == nil || a.key == "" {
		return
	}
	down, up := a.received.Load(), a.sent.Load()
	total := down + up
	if total <= 0 {
		return
	}
	if s.history == nil {
		s.history = make(map[string]workloadHistory)
	}
	h, exists := s.history[a.key]
	if !exists {
		if previous := s.historyKeys[s.historyNext]; previous != "" {
			delete(s.history, previous)
		}
		s.historyKeys[s.historyNext] = a.key
		s.historyNext = (s.historyNext + 1) % workloadHistoryLimit
	}
	size := math.Max(64<<10, math.Min(64<<20, float64(total)))
	fraction := float64(down) / float64(total)
	if h.Samples == 0 {
		h.Bytes, h.DownloadFraction = size, fraction
	} else {
		h.Bytes += .25 * (size - h.Bytes)
		h.DownloadFraction += .25 * (fraction - h.DownloadFraction)
	}
	if h.Samples < math.MaxUint32 {
		h.Samples++
	}
	s.history[a.key] = h
}

func (s *Scheduler) finishFlow(a *flowActivity) {
	if a == nil || a.finished.Swap(true) {
		return
	}
	s.mu.Lock()
	s.learnWorkloadLocked(a)
	s.mu.Unlock()
}

func (s *Scheduler) forecastLocked(key string, f Family) workloadForecast {
	result := workloadForecast{Bytes: defaultWorkloadBytes, DownloadFraction: .5}
	if h, ok := s.history[key]; ok && h.Samples > 0 {
		result.Bytes, result.DownloadFraction = h.Bytes, h.DownloadFraction
	}
	// A recent one-way phase is stronger evidence than an older transfer to the
	// same HTTPS endpoint. Idle/mixed traffic falls back to endpoint history.
	switch s.phase[f] {
	case TrafficDownload:
		result.DownloadFraction = 1
	case TrafficUpload:
		result.DownloadFraction = 0
	}
	return result
}

// completionScoreLocked estimates transfer time from available bandwidth and
// pending reservations. It never inspects encrypted payloads or claims to know
// the final size of a future request. CPU evaluation is a few scalar operations
// per adapter, while relaying and probing continue on independent goroutines.
func (s *Scheduler) completionScoreLocked(sl *Slot, f Family, forecast workloadForecast) (float64, bool) {
	down, up := s.capacityLocked(sl, f, 0), s.capacityLocked(sl, f, 1)
	policy := s.policies[sl.key]
	known := func(d int, hint float64) bool { return hint > 0 || sl.bandwidthSamples[f][d] >= 3 }
	if forecast.DownloadFraction > 0 && (!known(0, policy.DownloadMbps) || down < minMeasuredPeak) {
		return 0, false
	}
	if forecast.DownloadFraction < 1 && (!known(1, policy.UploadMbps) || up < minMeasuredPeak) {
		return 0, false
	}
	seconds := 0.0
	if forecast.DownloadFraction > 0 {
		seconds += forecast.Bytes * forecast.DownloadFraction / s.availableBandwidthLocked(sl, f, 0, down)
	}
	if forecast.DownloadFraction < 1 {
		seconds += forecast.Bytes * (1 - forecast.DownloadFraction) / s.availableBandwidthLocked(sl, f, 1, up)
	}
	// Probe destinations can differ from the app's server. Keep their influence
	// bounded in speed mode; the explicit latency preset uses the full RTT.
	seconds += math.Min(.05, sl.rtt[f].Seconds())
	return seconds, true
}

func (s *Scheduler) availableBandwidthLocked(sl *Slot, f Family, d int, capacity float64) float64 {
	if capacity <= 0 {
		return 0
	}
	load := sl.busy(f)
	connecting := max(int64(0), sl.actF[f].Load()-int64(len(sl.flows[f])))
	pending := float64(connecting) + sl.pendingWork[f]
	workload := float64(sl.sampledBusy[f]) + pending
	rate, physical := sl.rateIn[f], sl.linkRateIn
	if d == 1 {
		rate, physical = sl.rateOut[f], sl.linkRateOut
	}
	// Other address families and applications bound directly to the adapter also
	// consume its bandwidth. They cannot be represented by our own flow count.
	external := math.Max(0, physical-rate)
	capacity = math.Max(capacity*.01, capacity-external)
	if load == 0 {
		rate = 0
	}
	return math.Max(math.Max(0, capacity-rate)/(pending+1), capacity/(workload+1))
}

func (s *Scheduler) WorkloadModels() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.history) }

func (s *Scheduler) forecastReadyLocked(f Family, forecast workloadForecast) bool {
	live := 0
	for _, sl := range s.slots {
		if !s.bandwidthEligibleLocked(sl, f) {
			continue
		}
		live++
		p := s.policies[sl.key]
		if forecast.DownloadFraction > 0 && (s.capacityLocked(sl, f, 0) < minMeasuredPeak || p.DownloadMbps <= 0 && sl.bandwidthSamples[f][0] < 3) {
			return false
		}
		if forecast.DownloadFraction < 1 && (s.capacityLocked(sl, f, 1) < minMeasuredPeak || p.UploadMbps <= 0 && sl.bandwidthSamples[f][1] < 3) {
			return false
		}
	}
	return live > 0
}
