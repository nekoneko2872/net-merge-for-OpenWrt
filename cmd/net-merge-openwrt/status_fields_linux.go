package main

import "time"

// Export the observations already made by the probe workers; opening LuCI
// must not trigger a probe. LastOK is a successful probe, never a failed one.
type probeStatus struct {
	State       string
	RTT, Jitter float64
	Misses      int
	LastOK      int64
}

func probeSnapshot(l *Link, f int, enabled bool) probeStatus {
	var p probeStatus
	if !enabled {
		p.State = "off"
		return p
	}
	if l.Paths[f].Index == 0 {
		p.State = "no-path"
		return p
	}
	h := l.Health[f]
	switch {
	case h.Live:
		p.State = "up"
	case h.Missed > 0:
		p.State = "down"
	default:
		p.State = "pending"
	}
	p.RTT, p.Jitter = float64(h.RTT)/float64(time.Millisecond), float64(h.Jitter)/float64(time.Millisecond)
	p.Misses = h.Missed
	if !h.Last.IsZero() {
		p.LastOK = h.Last.Unix()
	}
	return p
}

// Explain only observable outcomes of shares(), never claim a measured flow
// distribution. "Normal routing" is not evidence that a WAN has failed.
func selectionReason(c Config, t Topology, l *Link) string {
	if l.Share > 0 {
		if c.Manual {
			return "weighted"
		}
		return "adaptive"
	}
	if l.Paths[0].Index == 0 {
		return "no-path"
	}
	if !l.Health[0].Live {
		if l.Health[0].Missed == 0 {
			return "pending"
		}
		return "down"
	}
	active := 0
	for _, other := range t.Links {
		if other.Health[0].Live {
			active++
		}
	}
	if c.Pause && active < 2 && (!c.Failover || l.Paths[0].Index == t.Default) {
		return "auto-pause"
	}
	for _, other := range t.Links {
		if other.Priority < l.Priority && (other.Health[0].Live || !c.Failover) {
			return "standby"
		}
	}
	return "normal"
}
