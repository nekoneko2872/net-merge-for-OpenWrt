package engine

import (
	"net-merge/internal/nics"
	"testing"
	"time"
)

func TestAutoUsesIdleHealthyLinkBeforeAddingAnotherBusyFlow(t *testing.T) {
	s := NewScheduler([]nics.Nic{nic("home", "127.0.0.1", 1), nic("tether", "127.0.0.2", 1)})
	s.SetAuto(true)
	home, tether := s.slots[0], s.slots[1]
	s.SetState(home, Fam4, true)
	s.SetState(tether, Fam4, true)
	home.bytesIn[Fam4].Add(100 * 125000)
	tether.bytesIn[Fam4].Add(2 * 125000)
	s.Tick(time.Second)
	for range 3 {
		sl := s.Acquire(map[string]struct{}{"tether": {}})
		s.track(sl, Fam4)
	}
	chosen := s.Acquire(nil)
	if chosen != tether {
		t.Fatalf("idle healthy tether was starved by its low throughput estimate: selected %s", chosen.Name)
	}
	s.Release(chosen)
}

func TestUploadPhaseDoesNotReuseDownloadWeight(t *testing.T) {
	s := NewScheduler([]nics.Nic{nic("home", "127.0.0.1", 1), nic("tether", "127.0.0.2", 1)})
	s.SetAuto(true)
	home, tether := s.slots[0], s.slots[1]
	const mbit = 125000
	home.bytesIn[Fam4].Add(100 * mbit)
	tether.bytesIn[Fam4].Add(60 * mbit)
	s.Tick(time.Second)
	for range 20 {
		home.bytesOut[Fam4].Add(100 * mbit)
		tether.bytesOut[Fam4].Add(10 * mbit)
		s.Tick(time.Second)
	}
	ratio := tether.weight[Fam4] / home.weight[Fam4]
	if ratio < 0.08 || ratio > 0.12 {
		t.Fatalf("upload phase inherited download capacity: got weight ratio %.3f, want about 0.1", ratio)
	}
}

func TestReferenceBandwidthIsIndependentOfObservedDemand(t *testing.T) {
	s := NewScheduler([]nics.Nic{nic("home", "127.0.0.1", 1), nic("tether", "127.0.0.2", 1)})
	s.SetAuto(true)
	s.SetPolicies(map[string]LinkPolicy{"home": {DownloadMbps: 100, UploadMbps: 100}, "tether": {DownloadMbps: 60, UploadMbps: 10}})
	a, b := s.slots[0], s.slots[1]
	if b.directionWeight[Fam4][TrafficDownload] != 0.6 || b.directionWeight[Fam4][TrafficUpload] != 0.1 {
		t.Fatal("reference speeds did not produce separate down/up weights")
	}
	a.bytesOut[Fam4].Add(100 * 125000)
	s.Tick(time.Second)
	if s.phase[Fam4] != TrafficUpload || b.weight[Fam4] != 0.1 {
		t.Fatal("upload selection did not use upload reference")
	}
	a.bytesIn[Fam4].Add(100 * 125000)
	s.Tick(time.Second)
	if s.phase[Fam4] != TrafficDownload || b.weight[Fam4] != 0.6 {
		t.Fatal("download selection did not use download reference")
	}
	for range 20 {
		s.Tick(time.Second)
	}
	if s.capacityLocked(b, Fam4, 1) != 10*125000 {
		t.Fatal("idle recovery inflated a manual upload reference")
	}
	s.ResetLearning()
	if s.capacityLocked(b, Fam4, 0) != 60*125000 || b.weight[Fam4] != 0.6 {
		t.Fatal("reset removed manual references")
	}
}

func TestDownAndExcludedLinksDoNotDisableAutomaticLearning(t *testing.T) {
	s := NewScheduler([]nics.Nic{nic("a", "127.0.0.1", 1), nic("b", "127.0.0.2", 1), nic("offline", "127.0.0.3", 1)})
	s.SetAuto(true)
	s.SetState(s.slots[2], Fam4, false)
	s.slots[0].bytesIn[Fam4].Add(100 * 125000)
	s.slots[1].bytesIn[Fam4].Add(60 * 125000)
	s.Tick(time.Second)
	if s.slots[1].weight[Fam4] != 0.6 {
		t.Fatal("a down unmeasured link forced equal weights")
	}
}

func TestReferenceWeightsRespectSpeedLimitAndQuota(t *testing.T) {
	s := NewScheduler([]nics.Nic{nic("a", "127.0.0.1", 1), nic("b", "127.0.0.2", 1)})
	s.SetAuto(true)
	s.SetLimit("b", 5)
	s.SetPolicies(map[string]LinkPolicy{"a": {DownloadMbps: 100, UploadMbps: 100}, "b": {DownloadMbps: 60, UploadMbps: 10}})
	if s.slots[1].directionWeight[Fam4][TrafficDownload] != 0.05 {
		t.Fatal("reference ignored a configured speed limit")
	}
	s.SetPolicies(map[string]LinkPolicy{"a": {DownloadMbps: 100, UploadMbps: 100}, "b": {DownloadMbps: 60, UploadMbps: 10, Blocked: true}})
	for range 5 {
		sl := s.Acquire(nil)
		if sl.Name != "a" {
			t.Fatal("idle-link policy bypassed quota")
		}
		s.Release(sl)
	}
}
