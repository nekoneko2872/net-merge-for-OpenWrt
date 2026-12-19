package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

type Counts struct {
	sync.Mutex
	totals
	source string
}

type totals struct {
	active, udp [maxLinks + 1]int64
}

func (c *Counts) apply(t Topology) string {
	c.Lock()
	defer c.Unlock()
	for _, l := range t.Links {
		l.Connections = c.active[l.ID]
		l.UDP = c.udp[l.ID]
	}
	return c.source
}

// A global nf_conntrack_count cannot tell which WAN owns a flow.
// Publish only complete snapshots from tables that expose marks.
func readTable(r io.Reader) (totals, bool) {
	var v totals
	s := bufio.NewScanner(r)
	for s.Scan() {
		id, udp, ok := procRow(s.Bytes())
		if !ok {
			return totals{}, false
		}
		if id > 0 {
			v.active[id]++
			if udp {
				v.udp[id]++
			}
		}
	}
	if s.Err() != nil {
		return totals{}, false
	}
	return v, true
}

func procID(field []byte) (int, bool) {
	if len(field) == 1 && field[0] == '0' {
		return 0, true
	}
	n, err := strconv.ParseUint(string(field), 0, 32)
	id := uint32(n) - tag
	if err != nil {
		return 0, false
	}
	if id == 0 || id > maxLinks {
		return 0, true
	}
	return int(id), true
}

// In the kernel's space-separated format the mark is usually near the end,
// after both address tuples. Find it directly instead of tokenizing both
// tuples. Only a managed mark needs a protocol lookup. Keep full-token
// parsing as a fallback for unusual separators or field-name substrings.
func procRow(line []byte) (int, bool, bool) {
	i := bytes.Index(line, []byte("mark="))
	if i < 0 {
		return 0, false, false
	}
	if i == 0 || line[i-1] == ' ' {
		value, _, _ := bytes.Cut(line[i+5:], []byte(" "))
		if id, ok := procID(value); ok {
			if id == 0 {
				return 0, false, true
			}
			before := line[:i]
			j := bytes.Index(before, []byte("udp"))
			if j < 0 {
				return id, false, true
			}
			if (j == 0 || before[j-1] == ' ') && j+3 < len(before) && before[j+3] == ' ' {
				return id, true, true
			}
		}
	}
	udp := false
	for field := range bytes.FieldsSeq(line) {
		if bytes.Equal(field, []byte("udp")) {
			udp = true
		}
		if value, found := bytes.CutPrefix(field, []byte("mark=")); found {
			id, ok := procID(value)
			return id, udp && id > 0, ok
		}
	}
	return 0, false, false
}

func (c *Counts) pollProc() {
	var v totals
	var source string
	for _, path := range []string{"/proc/net/nf_conntrack", "/proc/net/ip_conntrack"} {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		snapshot, ok := readTable(f)
		f.Close()
		if ok {
			v, source = snapshot, path
			break
		}
	}
	c.Lock()
	c.totals, c.source = v, source
	c.Unlock()
}
func attr(data []byte, k uint16) []byte {
	for len(data) >= 4 {
		n := int(binary.NativeEndian.Uint16(data))
		if n < 4 || n > len(data) {
			break
		}
		if binary.NativeEndian.Uint16(data[2:])&0x3fff == k {
			return data[4:n]
		}
		n = (n + 3) &^ 3
		if n > len(data) {
			break
		}
		data = data[n:]
	}
	return nil
}

// CTA_MARK; CTA_TUPLE_ORIG / CTA_TUPLE_PROTO / CTA_PROTO_NUM.
func flow(data []byte) (int, bool) {
	mark := attr(data, 8)
	if len(mark) != 4 {
		return 0, false
	}
	id := binary.BigEndian.Uint32(mark) - tag
	if id == 0 || id > maxLinks {
		return 0, false
	}
	proto := attr(attr(attr(data, 1), 2), 1)
	return int(id), len(proto) > 0 && proto[0] == unix.IPPROTO_UDP
}

func (c *Counts) watch() {
	for delay := time.Second; ; delay = min(time.Minute, delay*2) {
		c.receive()
		// Keep procfs scans and netlink retries off the scheduling path.
		until := time.Now().Add(delay)
		for time.Now().Before(until) {
			c.pollProc()
			time.Sleep(min(4*time.Second, time.Until(until)))
		}
	}
}
func (c *Counts) receive() {
	fd, e := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_NETFILTER)
	if e != nil {
		return
	}
	defer unix.Close(fd)
	unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, 256<<10)
	if unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: 1 | 4}) != nil {
		return
	}
	// Ask for a streaming dump once per subscription, never in a scheduler tick.
	var req [20]byte
	order := binary.NativeEndian
	order.PutUint32(req[:], 20)
	order.PutUint16(req[4:], 0x101)
	order.PutUint16(req[6:], unix.NLM_F_REQUEST|unix.NLM_F_DUMP)
	order.PutUint32(req[8:], 1)
	if unix.Sendto(fd, req[:], 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}) != nil {
		return
	}
	var initial totals
	dumping := true
	deadline := time.Now().Add(4 * time.Second)
	if unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 4}) != nil {
		return
	}
	buf := make([]byte, 65536)
	for {
		if dumping && time.Now().After(deadline) {
			return
		}
		n, _, flags, sa, e := unix.Recvmsg(fd, buf, nil, 0)
		if e == unix.EINTR {
			continue
		}
		if e != nil || n < 16 || flags&unix.MSG_TRUNC != 0 {
			return
		}
		if sa.(*unix.SockaddrNetlink).Pid != 0 {
			continue
		}
		for data := buf[:n]; len(data) >= 16; {
			size := int(order.Uint32(data))
			if size < 16 || size > len(data) {
				return
			}
			typ := order.Uint16(data[4:])
			if order.Uint16(data[6:])&unix.NLM_F_DUMP_INTR != 0 {
				return
			}
			switch typ {
			case unix.NLMSG_ERROR, unix.NLMSG_OVERRUN:
				return
			case unix.NLMSG_DONE:
				if !dumping || size >= 20 && order.Uint32(data[16:]) != 0 {
					return
				}
				if unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{}) != nil {
					return
				}
				c.Lock()
				c.totals, c.source = initial, "netlink"
				c.Unlock()
				dumping = false
			case 0x100, 0x102:
				if size >= 20 {
					id, udp := flow(data[20:size])
					if id != 0 {
						delta := int64(1)
						if typ == 0x102 {
							delta = -1
						}
						v := &initial
						if !dumping {
							c.Lock()
							v = &c.totals
						}
						v.active[id] = max(0, v.active[id]+delta)
						if udp {
							v.udp[id] = max(0, v.udp[id]+delta)
						}
						if !dumping {
							c.Unlock()
						}
					}
				}
			}
			size = (size + 3) &^ 3
			if size > len(data) {
				break
			}
			data = data[size:]
		}
	}
}
