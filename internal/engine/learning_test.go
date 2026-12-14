package engine

import (
	"net-merge/internal/nics"
	"testing"
	"time"
)

func TestBandwidthLearningSurvivesSameAddressRestart(t *testing.T) {
	ns := []nics.Nic{nic("a", "127.0.0.1", 1), nic("b", "127.0.0.2", 1)}
	s := NewScheduler(ns)
	s.SetAuto(true)
	for _, sl := range s.slots {
		sl.bandwidth[Fam4] = [2]float64{100 * 125000, 10 * 125000}
		sl.bandwidthSamples[Fam4] = [2]uint32{5, 5}
	}
	saved := s.ExportLearning()
	next := NewScheduler(ns)
	next.SetAuto(true)
	next.ImportLearning(saved)
	if next.slots[1].bandwidth[Fam4][1] != 10*125000 {
		t.Fatal("lost independent upload estimate")
	}
	saved.Links[0].Updated = time.Now().Add(-48 * time.Hour)
	saved.Links[1].IPv4 = "127.0.0.99"
	fresh := NewScheduler(ns)
	fresh.SetAuto(true)
	fresh.ImportLearning(saved)
	if fresh.slots[0].bandwidth[Fam4][0] != 0 || fresh.slots[1].bandwidth[Fam4][0] != 0 {
		t.Fatal("reused stale or different-network capacity")
	}
}
