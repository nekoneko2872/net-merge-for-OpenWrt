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

func TestExplicitProfileSurvivesAddressChange(t *testing.T) {
	before := nic("usb/old-ip", "192.0.2.20", 1)
	before.LearningProfile = "2/usb/same-provider"
	s := NewScheduler([]nics.Nic{before})
	s.slots[0].bandwidth[Fam4] = [2]float64{50 * 125000, 5 * 125000}
	s.slots[0].bandwidthSamples[Fam4] = [2]uint32{5, 3}
	saved := s.ExportLearning()
	if saved.Links[0].Profile != before.LearningProfile {
		t.Fatal("explicit profile wasn't persisted")
	}
	after := nic("usb/new-ip", "192.0.2.21", 1)
	after.LearningProfile = before.LearningProfile
	next := NewScheduler([]nics.Nic{after})
	next.ImportLearning(saved)
	if sl := next.slots[0]; sl.bandwidth[Fam4] != s.slots[0].bandwidth[Fam4] || sl.bandwidthSamples[Fam4] != ([2]uint32{1, 1}) {
		t.Fatal("estimates were not reused at low confidence")
	}
	other := after
	other.LearningProfile = "2/usb/different-provider"
	different := NewScheduler([]nics.Nic{other})
	different.ImportLearning(saved)
	if different.slots[0].bandwidth[Fam4] != ([2]float64{}) {
		t.Fatal("learned capacities leaked between profiles")
	}
	saved.Links[0].Updated = time.Now().Add(-25 * time.Hour)
	expired := NewScheduler([]nics.Nic{after})
	expired.ImportLearning(saved)
	if expired.slots[0].bandwidth[Fam4] != ([2]float64{}) {
		t.Fatal("stale profile wasn't expired")
	}
}
