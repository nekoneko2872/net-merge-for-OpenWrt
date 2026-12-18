package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func dial(ctx context.Context, p Path, mark uint32, target string) (net.Conn, error) {
	d := net.Dialer{Timeout: 1500 * time.Millisecond, LocalAddr: &net.TCPAddr{IP: net.ParseIP(p.IP)}, Control: func(_, _ string, raw syscall.RawConn) error {
		var err error
		e := raw.Control(func(fd uintptr) {
			err = unix.SetsockoptString(int(fd), unix.SOL_SOCKET, unix.SO_BINDTODEVICE, p.Dev)
			if err == nil {
				err = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_MARK, int(mark))
			}
		})
		if e != nil {
			return e
		}
		return err
	}}
	return d.DialContext(ctx, "tcp", target)
}

func check(ctx context.Context, c Config, t Topology) {
	var group sync.WaitGroup
	for _, l := range t.Links {
		for f, p := range l.Paths {
			h := &l.Health[f]
			if p.Index == 0 || time.Now().Before(h.Next) {
				continue
			}
			target := c.Probe
			if f == 1 {
				target = c.Probe6
			} else if l.Probe != "" {
				target = l.Probe
			} else if h.Missed%2 == 1 {
				target = c.Alternate
			}
			group.Go(func() {
				start := time.Now()
				conn, err := dial(ctx, p, l.mark(), target)
				elapsed := time.Since(start)
				delay := time.Duration(c.Interval) * time.Second
				if err == nil {
					conn.Close()
					if h.RTT == 0 || !h.Live {
						h.RTT = elapsed
					} else {
						h.RTT += (elapsed - h.RTT) / 4
					}
					h.Live = true
					h.Last = time.Now()
					h.Missed = 0
				} else {
					h.Missed = min(h.Missed+1, 16)
					if h.Missed >= c.Misses || time.Since(h.Last) > time.Duration(c.Misses+1)*delay {
						h.Live = false
						h.RTT = 0
						delay = min(time.Minute, delay<<min(4, max(0, h.Missed-c.Misses)))
					}
				}
				h.Next = start.Add(delay)
			})
		}
	}
	group.Wait()
}

func counters(t Topology) (bool, error) {
	data, e := os.ReadFile("/proc/net/dev")
	if e != nil {
		return false, e
	}
	devs := map[string][2]uint64{}
	for _, line := range strings.Split(string(data), "\n") {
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
	return sampleCounters(t, devs, time.Now()), nil
}

// An uplink can unplug between the netifd dump and this sysfs sample.
// Withdraw only the missing path instead of tearing down healthy WANs.
func sampleCounters(t Topology, devs map[string][2]uint64, now time.Time) (lost bool) {
	for _, l := range t.Links {
		totals := [2]uint64{}
		for f, p := range l.Paths {
			if p.Index == 0 || f == 1 && l.Paths[0].Index != 0 && p.Dev == l.Paths[0].Dev {
				continue
			}
			b, ok := devs[p.Dev]
			if !ok {
				l.Paths[f] = Path{}
				l.Health[f] = Health{}
				l.Sampled = time.Time{}
				lost = true
				continue
			}
			totals[0] += b[0]
			totals[1] += b[1]
		}
		seconds := now.Sub(l.Sampled).Seconds()
		for d, v := range totals {
			l.Rate[d] = 0
			if !l.Sampled.IsZero() && v >= l.Total[d] && seconds > 0 {
				l.Rate[d] = float64(v-l.Total[d]) / seconds
			}
		}
		l.Total = totals
		l.Sampled = now
	}
	return lost
}

// Optional, administrator-provided HTTP reference server. One transfer at a
// time, no redirects, DNS or user data. Bound both bytes and elapsed time.
const referenceSize = 8 << 20

type measurement struct {
	Key  string
	Rate [2]float64
	Err  error
}

func measure(ctx context.Context, p Path, mark uint32, server string, up bool, buf []byte) (float64, error) {
	conn, e := dial(ctx, p, mark, server)
	if e != nil {
		return 0, e
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	method, path, size := "GET", "/__down?bytes=8388608", 0
	if up {
		method, path, size = "POST", "/__up", referenceSize
	}
	if _, e = fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\nContent-Length: %d\r\n\r\n", method, path, server, size); e != nil {
		return 0, e
	}
	start := time.Now()
	if up {
		clear(buf)
		for n := 0; n < referenceSize; n += len(buf) {
			if _, e = conn.Write(buf); e != nil {
				return 0, e
			}
		}
	}
	reader := bufio.NewReader(conn)
	line, e := reader.ReadSlice('\n')
	if e != nil || !strings.HasPrefix(string(line), "HTTP/1.1 2") && !strings.HasPrefix(string(line), "HTTP/1.0 2") {
		return 0, fmt.Errorf("invalid reference response")
	}
	for i := 0; ; i++ {
		line, e = reader.ReadSlice('\n')
		if e != nil || i > 64 {
			return 0, fmt.Errorf("invalid reference headers")
		}
		if len(line) == 2 {
			break
		}
	}
	if !up {
		for n := 0; n < referenceSize; n += len(buf) {
			if _, e = io.ReadFull(reader, buf); e != nil {
				return 0, e
			}
		}
	}
	return referenceSize / time.Since(start).Seconds(), nil
}
func measureEligible(l *Link) bool { return l.Measure && l.Paths[0].Index != 0 }

func measurementCount(t Topology) int {
	n := 0
	for _, l := range t.Links {
		if measureEligible(l) {
			n++
		}
	}
	return n
}

func measureAll(ctx context.Context, t Topology, server string, results chan<- measurement) {
	defer close(results)
	buf := make([]byte, 32<<10)
	for _, l := range t.Links {
		if !measureEligible(l) || ctx.Err() != nil {
			continue
		}
		m := measurement{Key: l.Key}
		for d := range m.Rate {
			m.Rate[d], m.Err = measure(ctx, l.Paths[0], l.mark(), server, d == 1, buf)
			if m.Err != nil {
				break
			}
		}
		select {
		case results <- m:
		case <-ctx.Done():
			return
		}
	}
}
