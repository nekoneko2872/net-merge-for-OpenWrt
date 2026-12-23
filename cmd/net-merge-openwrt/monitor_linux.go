package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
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

// Only the controller goroutine reads/writes pending and Health. The worker
// receives copied dial arguments; the job pointer is an opaque generation tag.
type probeJob struct {
	link   *Link
	family int
	cancel context.CancelFunc
}
type probeResult struct {
	job        *probeJob
	start, end time.Time
	ok         bool
}
type probeSet struct {
	pending [maxLinks + 1][2]*probeJob
	done    chan probeResult
	workers sync.WaitGroup
}

func (ps *probeSet) stop() {
	for id := range ps.pending {
		for f, j := range ps.pending[id] {
			if j != nil {
				j.cancel()
				ps.pending[id][f] = nil
			}
		}
	}
}

type probeFunc func(context.Context, Path, uint32, string) bool

func probeTCP(ctx context.Context, p Path, mark uint32, target string) bool {
	conn, err := dial(ctx, p, mark, target)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// Launch due work without blocking the controller. Return the next unstarted
// deadline; outstanding jobs wake the controller through done instead. Rescan
// after each result or topology change, so no timer can outlive a path.
func (ps *probeSet) schedule(ctx context.Context, c Config, t Topology, probe probeFunc) time.Time {
	return ps.scheduleAt(ctx, c, t, probe, time.Now())
}

func (ps *probeSet) scheduleAt(ctx context.Context, c Config, t Topology, probe probeFunc, now time.Time) time.Time {
	if ps.done == nil {
		ps.done = make(chan probeResult, 2*maxLinks)
	}
	var current [maxLinks + 1]*Link
	for _, l := range t.Links {
		current[l.ID] = l
	}
	var next time.Time
	for id, l := range current {
		for f, j := range ps.pending[id] {
			// updateTopology preserves *Link only when key and BOTH paths match.
			// sampleCounters can also withdraw a path in place before a rescan.
			if j != nil && (l != j.link || l.Paths[f].Index == 0) {
				j.cancel()
				ps.pending[id][f], j = nil, nil
			}
			if l == nil || j != nil || l.Paths[f].Index == 0 {
				continue
			}
			if due := l.Health[f].Next; now.Before(due) {
				if next.IsZero() || due.Before(next) {
					next = due
				}
				continue
			}
			target := c.Probe
			if f == 1 {
				target = c.Probe6
			} else if l.Probe != "" {
				target = l.Probe
			} else if l.Health[f].alternateNext {
				target = c.Alternate
			}
			sub, cancel := context.WithCancel(ctx)
			job := &probeJob{link: l, family: f, cancel: cancel}
			ps.pending[id][f] = job
			p, mark := l.Paths[f], l.mark()
			ps.workers.Go(func() {
				start := time.Now()
				ok := probe(sub, p, mark, target)
				r := probeResult{job: job, start: start, end: time.Now(), ok: ok}
				select {
				case ps.done <- r:
				case <-sub.Done():
				}
			})
		}
	}
	return next
}

// Configuration normally validates these endpoints. A per-link override and
// IPv6 each have only one approved destination; two ports on one IP are not
// independent witnesses and must not accelerate withdrawal.
func independentIPv4Targets(c Config, j *probeJob) bool {
	if j.family != 0 || j.link.Probe != "" || !validTarget(c.Probe, false) || !validTarget(c.Alternate, false) {
		return false
	}
	a, _ := netip.ParseAddrPort(c.Probe)
	b, _ := netip.ParseAddrPort(c.Alternate)
	return a.Addr() != b.Addr()
}

// Return true only when forwarding eligibility changed. RTT changes feed the
// next regular score update; they don't trigger another sample or nft update.
func (ps *probeSet) apply(r probeResult, c Config) bool {
	j := r.job
	if ps.pending[j.link.ID][j.family] != j {
		return false
	}
	j.cancel()
	ps.pending[j.link.ID][j.family] = nil
	h := &j.link.Health[j.family]
	wasLive := h.Live
	delay := time.Duration(c.Interval) * time.Second
	if r.ok {
		h.alternateNext = false
		raw := r.end.Sub(r.start)
		if !h.Live || h.RTT == 0 {
			h.RTT = raw
		} else {
			h.RTT += (raw - h.RTT) / 4
		}
		if h.LastRawRTT > 0 {
			delta := (raw - h.LastRawRTT).Abs()
			h.Jitter += (delta - h.Jitter) / 4
		}
		h.LastRawRTT, h.Live, h.Last, h.Missed = raw, true, r.end, 0
	} else {
		// Rotation must outlive the saturated backoff counter.
		h.alternateNext = !h.alternateNext
		h.Missed = min(h.Missed+1, 16)
		if h.Missed >= c.Misses || r.end.Sub(h.Last) > time.Duration(c.Misses+1)*delay {
			h.Live = false
			h.RTT, h.Jitter, h.LastRawRTT = 0, 0, 0
			// Limit recovery latency without polling faster than an operator's
			// chosen healthy interval. Default (5 s) saturates at 10 s.
			delay = min(max(10*time.Second, delay), delay<<min(4, max(0, h.Missed-c.Misses)))
		}
	}
	h.Next = r.start.Add(delay)
	// One early, sequential cross-check per streak, never two misses for
	// one attempt. A fast refusal still leaves a short quiet period.
	if !r.ok && wasLive && h.Live && h.Missed == 1 && independentIPv4Targets(c, j) {
		h.Next = r.end.Add(250 * time.Millisecond)
	}
	return h.Live != wasLive
}

func counters(t Topology) (bool, error) {
	data, e := os.ReadFile("/proc/net/dev")
	if e != nil {
		return false, e
	}
	return sampleCounters(t, parseDeviceCounters(string(data)), time.Now()), nil
}

// The controller samples counters every tick. Avoid allocating a slice of
// every line and all sixteen columns for each interface (most are unused).
func parseDeviceCounters(data string) map[string][2]uint64 {
	devs := map[string][2]uint64{}
	for line := range strings.SplitSeq(data, "\n") {
		dev, stats, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		var rx, tx string
		n := 0
		for field := range strings.FieldsSeq(stats) {
			if n == 0 {
				rx = field
			} else if n == 8 {
				tx = field
			}
			n++
			if n == 16 {
				break
			}
		}
		if n < 16 {
			continue
		}
		r, _ := strconv.ParseUint(rx, 10, 64)
		w, _ := strconv.ParseUint(tx, 10, 64)
		devs[strings.TrimSpace(dev)] = [2]uint64{r, w}
	}
	return devs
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
