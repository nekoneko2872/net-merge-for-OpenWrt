package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestProcRowFieldBoundaries(t *testing.T) {
	for _, tc := range []struct {
		line string
		id   int
		udp  bool
		ok   bool
	}{
		{"ipv4 2 udp 17 20 src=192.0.2.10 mark=0x4e4d0001 use=1", 1, true, true},
		{"udp 17 20 mark=0x4e4d0001", 1, true, true},
		{"tcp 6 src=udp mark=0x4e4d0001", 1, false, true},
		{"tcp remark=0 mark=0x4e4d0001 use=1", 1, false, true},
		{"ipv6\t10\tudp\t17\tmark=0x4e4d0001\tuse=2", 1, true, true},
		{"udp\u00a0mark=0x4e4d0001\u00a0use=1", 1, true, true},
		{"udp remark=0x4e4d0001", 0, false, false},
		{"tcp mark= mark=0", 0, false, false},
		{"udp mark=0x100000000", 0, false, false},
		{"tcp mark=0 mark=0x4e4d0001", 0, false, true},
		{"tcp mark=0x4e4d0001 udp", 1, false, true},
		{"ipv4 2 udp 17 mark=0xffffffff", 0, false, true},
	} {
		id, udp, ok := procRow([]byte(tc.line))
		if id != tc.id || udp != tc.udp || ok != tc.ok {
			t.Errorf("%q: got (%d,%v,%v); want (%d,%v,%v)", tc.line, id, udp, ok, tc.id, tc.udp, tc.ok)
		}
	}
}

// Normalized procfs snapshots, no kernel features or network access required.
// Measures readTable (including scanning), not router forwarding throughput.
func BenchmarkProcConntrackSnapshot(b *testing.B) {
	for _, marked := range []bool{true, false} {
		b.Run(fmt.Sprintf("managed=%v", marked), func(b *testing.B) {
			var table strings.Builder
			const rows = 8192
			for i := range rows {
				protocol := "tcp 6 7440 ESTABLISHED"
				if i%4 == 0 {
					protocol = "udp 17 20"
				}
				mark := 0
				if marked {
					mark = tag + i%maxLinks + 1
				}
				fmt.Fprintf(&table, "ipv4 2 %s src=192.0.2.20 dst=198.51.100.41 sport=%d dport=443 src=198.51.100.41 dst=192.0.2.20 sport=443 dport=%d [ASSURED] mark=%d use=1\n", protocol, i+1024, i+1024, mark)
			}
			data := table.String()
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, ok := readTable(strings.NewReader(data)); !ok {
					b.Fatal("snapshot rejected")
				}
			}
		})
	}
}
