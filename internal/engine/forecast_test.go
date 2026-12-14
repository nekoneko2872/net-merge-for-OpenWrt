package engine

import (
	"context"
	"fmt"
	"io"
	"net"
	"net-merge/internal/nics"
	"testing"
	"time"
)

func forecastScheduler() *Scheduler {
	s := NewScheduler([]nics.Nic{nic("home", "127.0.0.1", 1), nic("tether", "127.0.0.2", 1)})
	s.SetAuto(true)
	s.SetPolicies(map[string]LinkPolicy{"home": {DownloadMbps: 100, UploadMbps: 100}, "tether": {DownloadMbps: 60, UploadMbps: 10}})
	s.phase[Fam4] = TrafficDownload
	return s
}

func TestHeavyTransferPrefersSpareFastLinkOverIdleSlowerLink(t *testing.T) {
	s := forecastScheduler()
	home := s.Acquire(map[string]struct{}{"tether": {}})
	a := s.trackFlow(home, Fam4, "tcp|background:443")
	a.record(true, 125000)
	home.bytesIn[Fam4].Add(125000)
	s.Tick(time.Second)
	chosen := s.Acquire(nil)
	if chosen.Name != "home" {
		t.Fatal("a light background flow diverted a heavy transfer onto the slower link")
	}
	s.Release(chosen)
}
func TestHeavyTransferUsesSecondLinkWhenFastLinkIsSaturated(t *testing.T) {
	s := forecastScheduler()
	home := s.Acquire(map[string]struct{}{"tether": {}})
	a := s.track(home, Fam4)
	a.record(true, 100*125000)
	home.bytesIn[Fam4].Add(100 * 125000)
	s.Tick(time.Second)
	chosen := s.Acquire(nil)
	if chosen.Name != "tether" {
		t.Fatal("did not use faster available headroom on the second link")
	}
	s.Release(chosen)
}
func TestSmallPendingWorkDoesNotReserveWholeFastLink(t *testing.T) {
	s := forecastScheduler()
	sample := &flowActivity{key: "tcp|small:443"}
	sample.record(true, 1024)
	s.finishFlow(sample)
	home := s.Acquire(map[string]struct{}{"tether": {}})
	s.trackFlow(home, Fam4, sample.key)
	chosen := s.Acquire(nil)
	if chosen.Name != "home" {
		t.Fatal("a predicted small pending response reserved a whole fast flow")
	}
	s.Release(chosen)
}
func TestPredictionIncludesOtherApplicationsUsingTheAdapter(t *testing.T) {
	s := forecastScheduler()
	s.slots[0].linkRateIn = 95 * 125000
	chosen := s.Acquire(nil)
	if chosen.Name != "tether" {
		t.Fatal("ignored adapter traffic bypassing net-merge")
	}
	s.Release(chosen)
}
func TestWorkloadHistoryBoundedAndFinishIdempotent(t *testing.T) {
	s := forecastScheduler()
	for i := 0; i < workloadHistoryLimit+100; i++ {
		a := &flowActivity{key: fmt.Sprint(i)}
		a.record(true, 2<<20)
		s.finishFlow(a)
		s.finishFlow(a)
	}
	if len(s.history) != workloadHistoryLimit {
		t.Fatal("history grew beyond its bound", len(s.history))
	}
	last := s.history[fmt.Sprint(workloadHistoryLimit+99)]
	if last.Samples != 1 {
		t.Fatal("a double close trained twice")
	}
	s.ResetLearning()
	if len(s.history) != 0 {
		t.Fatal("reset retained old transfer history")
	}
	if s.capacityLocked(s.slots[1], Fam4, 0) != 60*125000 {
		t.Fatal("reset lost a reference speed")
	}
}
func TestFlowHistoryLearnsDirectionAfterIdlePhase(t *testing.T) {
	s := forecastScheduler()
	a := &flowActivity{key: "tcp|upload:443"}
	a.record(false, 8<<20)
	s.finishFlow(a)
	s.Tick(4 * time.Second)
	f := s.forecastLocked(a.key, Fam4)
	if f.DownloadFraction != 0 || f.Bytes != 8<<20 {
		t.Fatal("did not learn upload workload", f)
	}
}

func TestTCPWorkloadLearnsTheResponseAfterRequestHalfClose(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan error, 1)
	go func() {
		c, e := listener.Accept()
		if e != nil {
			done <- e
			return
		}
		defer c.Close()
		if _, e = io.ReadAll(c); e == nil {
			_, e = c.Write(make([]byte, 4096))
		}
		done <- e
	}()
	s := NewScheduler([]nics.Nic{nic("loopback", "127.0.0.1", 1)})
	b := NewBalancer(s)
	c, err := b.DialPinned(context.Background(), "127.0.0.1", listener.Addr().(*net.TCPAddr).Port)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Write(make([]byte, 2048)); err != nil {
		t.Fatal(err)
	}
	c.(interface{ CloseWrite() error }).CloseWrite()
	if s.slots[0].busy(Fam4) != 1 {
		t.Fatal("request half-close released a response that was still in flight")
	}
	received, err := io.ReadAll(c)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if len(received) != 4096 {
		t.Fatal("response missing")
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	h := s.history[workloadKey("tcp", listener.Addr().String())]
	if h.Samples != 1 || h.DownloadFraction < .66 || h.DownloadFraction > .67 {
		t.Fatal("history finished at half-close before the response", h)
	}
}
