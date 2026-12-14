package engine

import (
	"fmt"
	"net-merge/internal/nics"
	"testing"
	"time"
)

func BenchmarkAcquireIdleFlows(b *testing.B) {
	for _, count := range []int{0, 1000, 20000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			s := NewScheduler([]nics.Nic{nic("A", "127.0.0.1", 1), nic("B", "127.0.0.2", 1)})
			s.SetAuto(true)
			for i := 0; i < count; i++ {
				sl := s.slots[i%2]
				sl.actF[Fam4].Add(1)
				s.track(sl, Fam4)
			}
			s.Tick(3 * time.Second)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				sl := s.Acquire(nil)
				s.Release(sl)
			}
		})
	}
}

func BenchmarkAcquireCompletionForecast(b *testing.B) {
	s := forecastScheduler()
	sample := &flowActivity{key: "tcp|large:443"}
	sample.record(true, 16<<20)
	s.finishFlow(sample)
	route := Route{workloadKey: sample.key}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sl := s.AcquireRoute(Fam4, nil, route)
		s.Release(sl)
	}
}
