package main

import (
	"bufio"
	"context"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"
)

// Read-only, opt-in fixture: pd-lan has 2001:db8:ad00:1::7/64; pd-wan
// has only a link-local and mark(tag+1) selects its default via fe80::2.
// The isolated test peer echoes its observed TCP source address (one line).
// Unmarked traffic in this fixture has no route to 2001:db8:fe::2.
func TestPDGuestProbe(t *testing.T) {
	if os.Getenv("NET_MERGE_PD_GUEST") != "1" {
		t.Skip("requires isolated two-link PD fixture")
	}
	n := Interface{Up: true, Device: "pd-wan", V6: []Address{{Address: "fe80::1", Mask: 64}},
		Delegated: []delegatedPrefix{{Address: Address{Address: "2001:db8:ad00::", Mask: 56}, Assigned: map[string]Address{"lan": {Address: "2001:db8:ad00:1::", Mask: 64}}}},
		Routes:    []Route{{Target: "::", Nexthop: "fe80::2"}}}
	p := path(n, 1, func(d []delegatedPrefix, usable func(netip.Addr) bool) netip.Addr {
		return selectPDSource(d, readPDLocals(map[string]string{"lan": "pd-lan"}), usable)
	})
	if p.IP != "2001:db8:ad00:1::7" {
		t.Fatalf("kernel/netifd source: %+v", p)
	}
	dst := "[2001:db8:fe::2]:27841"
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if conn, e := (&net.Dialer{Timeout: 250 * time.Millisecond}).DialContext(ctx, "tcp6", dst); e == nil {
		conn.Close()
		t.Fatal("fixture must have no unmarked path to peer")
	}
	conn, err := dial(ctx, p, tag+1, dst)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	from, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || strings.TrimSpace(from) != p.IP {
		t.Fatalf("peer source %q; err=%v", from, err)
	}
	t.Logf("PD source confirmed by remote TCP endpoint: %s via %s", p.IP, p.Dev)
}
