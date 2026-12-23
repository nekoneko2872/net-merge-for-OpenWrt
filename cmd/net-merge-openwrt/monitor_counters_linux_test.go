package main

import (
	"fmt"
	"maps"
	"strconv"
	"strings"
	"testing"
)

// Baseline before iterator conversion. Also provides the compatibility oracle
// for malformed inputs and whitespace in the equivalence tests.
func oldDeviceCounters(data string) map[string][2]uint64 {
	devs := map[string][2]uint64{}
	for _, line := range strings.Split(data, "\n") {
		dev, stats, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(stats)
		if len(fields) < 16 {
			continue
		}
		rx, _ := strconv.ParseUint(fields[0], 10, 64)
		tx, _ := strconv.ParseUint(fields[8], 10, 64)
		devs[strings.TrimSpace(dev)] = [2]uint64{rx, tx}
	}
	return devs
}

func devCounterData(n int) string {
	var b strings.Builder
	b.WriteString("Inter-|   Receive                                                |  Transmit\n")
	b.WriteString(" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n")
	for i := range n {
		fmt.Fprintf(&b, "  veth%d: %d 243 0 0 0 0 0 0 %d 109 0 0 0 0 0 0\n", i, 123456789+i, 987654321+i)
	}
	return b.String()
}

func TestParseDeviceCounters(t *testing.T) {
	fixed := "  bad-rx: x 0 0 0 0 0 0 0 25 0 0 0 0 0 0 0\n" +
		"  bad-tx: 21 0 0 0 0 0 0 0 x 0 0 0 0 0 0 0\n" +
		"  rx-overflow: 18446744073709551616 0 0 0 0 0 0 0 31 0 0 0 0 0 0 0\n" +
		"  short: 12 0 0 0 0 0 0 0 24\n" +
		"  mixed:\t 12 0 0 0 0 0 0 0\u00a025 0 0 0 0 0 0 0\r\n" +
		"  empty:\n  mixed: 1 2 3\n" +
		"  extra: 9 1 2 3 4 5 6 7 8 9 1 2 3 4 5 6 ignored\n"
	for _, data := range []string{fixed, "", devCounterData(3), devCounterData(64), fixed + devCounterData(5)} {
		if got, want := parseDeviceCounters(data), oldDeviceCounters(data); !maps.Equal(got, want) {
			t.Fatalf("parser differs for %q: got %v, want %v", data, got, want)
		}
	}
}

func BenchmarkDeviceCounters(b *testing.B) {
	for _, n := range []int{8, 32, 128} {
		data := devCounterData(n)
		for _, parser := range []struct {
			name string
			fn   func(string) map[string][2]uint64
		}{{"baseline", oldDeviceCounters}, {"iterator", parseDeviceCounters}} {
			b.Run(fmt.Sprintf("%d/%s", n, parser.name), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(data)))
				for b.Loop() {
					if len(parser.fn(data)) != n {
						b.Fatal("missing interface")
					}
				}
			})
		}
	}
}
