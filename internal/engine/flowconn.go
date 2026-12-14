package engine

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
	"sync/atomic"

	"net-merge/internal/nics"
)

// slotConn counts a pinned TCP flow's bytes and releases its slot on Close. It exposes
// CloseRead/CloseWrite because the TUN relay half-closes each direction separately.
type slotConn struct {
	*net.TCPConn
	sl         *Slot
	fam        Family
	s          *Scheduler
	once       sync.Once
	halfClosed atomic.Uint32
	activity   *flowActivity
}

func (c *slotConn) Read(p []byte) (int, error) {
	if pair := c.sl.limit.Load(); pair != nil && len(p) > pair.chunk {
		p = p[:pair.chunk] // hand out a chunk at a time, so a limited flow stays smooth
	}
	n, err := c.TCPConn.Read(p)
	if n > 0 {
		c.sl.bytesIn[c.fam].Add(int64(n))
		if c.activity != nil {
			c.activity.record(true, n)
		}
		c.sl.throttle(true, n)
	}
	return n, err
}

func (c *slotConn) Write(p []byte) (int, error) {
	n, err := c.sl.writePaced(c.TCPConn, p, false)
	c.sl.bytesOut[c.fam].Add(int64(n))
	if c.activity != nil {
		c.activity.record(false, n)
	}
	return n, err
}

// A write half-close can precede a large response. Keep tracking until both halves
// or the whole socket close; Tick discounts retained sockets once they become idle.
func (c *slotConn) release() {
	c.once.Do(func() {
		c.s.untrack(c.sl, c.fam, c.activity)
		c.s.ReleaseFor(c.sl, c.fam)
	})
}

func (c *slotConn) CloseRead() error {
	if c.halfClosed.Or(1)|1 == 3 {
		c.release()
	}
	return c.TCPConn.CloseRead()
}
func (c *slotConn) CloseWrite() error {
	if c.halfClosed.Or(2)|2 == 3 {
		c.release()
	}
	return c.TCPConn.CloseWrite()
}
func (c *slotConn) Close() error { c.release(); c.s.finishFlow(c.activity); return c.TCPConn.Close() }

// DialPinned is DialTCP for front-ends that hand the conn to someone else to pump.
func (b *Balancer) DialPinned(ctx context.Context, host string, port int) (net.Conn, error) {
	c, sl, f, err := b.DialTCP(ctx, host, port)
	if err != nil {
		return nil, err
	}
	return &slotConn{TCPConn: c.(*net.TCPConn), sl: sl, fam: f, s: b.S, activity: b.S.trackFlow(sl, f, workloadKey("tcp", net.JoinHostPort(host, strconv.Itoa(port))))}, nil
}

type slotPacketConn struct {
	net.PacketConn
	sl       *Slot
	fam      Family
	s        *Scheduler
	activity *flowActivity
	once     sync.Once
	bal      *Balancer
}

func (c *slotPacketConn) Close() error {
	c.once.Do(func() {
		c.s.untrack(c.sl, c.fam, c.activity)
		c.s.ReleaseFor(c.sl, c.fam)
		c.s.finishFlow(c.activity)
		if c.bal != nil {
			c.bal.udpSessions.Add(-1)
		}
	})
	return c.PacketConn.Close()
}

func (c *slotPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, a, err := c.PacketConn.ReadFrom(p)
	if n > 0 {
		c.sl.bytesIn[c.fam].Add(int64(n))
		c.sl.throttlePacket(true, n)
		c.activity.record(true, n)
	}
	return n, a, err
}

func (c *slotPacketConn) WriteTo(p []byte, a net.Addr) (int, error) {
	c.sl.throttlePacket(false, len(p))
	n, err := c.PacketConn.WriteTo(p, a)
	c.sl.bytesOut[c.fam].Add(int64(n))
	c.activity.record(false, n)
	return n, err
}

// ListenUDP opens a UDP socket pinned to one NIC (a UDP "flow" = the socket, so every datagram
// of that flow leaves the same way). Active UDP traffic participates in load balancing,
// while the shared idle-flow sampling discounts quiet sessions.
func (b *Balancer) ListenUDP(ctx context.Context, f Family) (net.PacketConn, error) {
	if n := b.udpSessions.Add(1); b.MaxUDPSessions > 0 && n > int64(b.MaxUDPSessions) {
		b.udpSessions.Add(-1)
		return nil, errors.New("UDP session limit reached")
	}
	owned := false
	defer func() {
		if !owned {
			b.udpSessions.Add(-1)
		}
	}()
	network := "udp4"
	if f == Fam6 {
		network = "udp6"
	}
	tried := map[string]struct{}{}
	route := routeFrom(ctx)
	if route.Destination.IsValid() {
		route.workloadKey = workloadKey("udp", route.Destination.String())
	}
	lastErr := errors.New("no usable network adapter")
	for {
		sl := b.S.AcquireRoute(f, tried, route)
		if sl == nil {
			return nil, lastErr
		}
		tried[sl.key] = struct{}{}
		lc := net.ListenConfig{Control: nics.ForceEgress(sl.Index, f == Fam6)}
		pc, err := lc.ListenPacket(ctx, network, net.JoinHostPort(sl.ip(f).String(), "0"))
		if err != nil {
			b.S.ReleaseFor(sl, f)
			if classify(err).linkDown {
				b.S.Fail(sl, f, b.FailCooldown)
			}
			lastErr = err
			continue
		}
		owned = true
		return &slotPacketConn{PacketConn: pc, sl: sl, fam: f, s: b.S, activity: b.S.trackFlow(sl, f, route.workloadKey), bal: b}, nil
	}
}
