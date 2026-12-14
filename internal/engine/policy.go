package engine

import (
	"context"
	"net/netip"
	"time"
)

// LinkPolicy affects only new flows; changing it never moves established TCP connections.
type LinkPolicy struct {
	Mode                     string
	Metered                  bool
	Blocked                  bool
	DownloadMbps, UploadMbps float64 // measured reference capacity, not a speed limit
}
type Flow struct {
	Protocol            string
	Source, Destination netip.AddrPort
}
type Route struct {
	Adapter     string
	Fallback    bool
	LowLatency  bool
	SaveData    bool
	Destination netip.AddrPort
	workloadKey string
}
type routeKey struct{}

func WithRoute(ctx context.Context, route Route) context.Context {
	return context.WithValue(ctx, routeKey{}, route)
}
func routeFrom(ctx context.Context) Route { r, _ := ctx.Value(routeKey{}).(Route); return r }

func (s *Scheduler) SetPolicies(p map[string]LinkPolicy) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.policies = make(map[string]LinkPolicy, len(p))
	for k, v := range p {
		s.policies[k] = v
	}
	s.reweightBandwidthLocked()
}

func (s *Scheduler) SetProbeResult(sl *Slot, f Family, addr *slotAddr, up bool, rtt float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !sl.present || sl.addr.Load() != addr {
		return
	}
	if up {
		sl.state[f], sl.downUntil[f] = stateUp, time.Time{}
		sl.rtt[f] = time.Duration(rtt * float64(time.Millisecond))
	} else {
		sl.state[f] = stateDown
	}
}
