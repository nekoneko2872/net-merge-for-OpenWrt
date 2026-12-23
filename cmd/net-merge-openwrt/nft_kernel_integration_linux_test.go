//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// Optional real-kernel regression, not part of normal go test:
// NET_MERGE_NFT_TEST=1 go test -count=1 -run '^TestNftKernelIncremental$' ./cmd/net-merge-openwrt
// Requires ip, nft, conntrack kernel support, and permission to create a NEW
// network namespace. Never load rules in the caller's namespace. A requested
// test missing prerequisites fails (rather than silently passing).
func TestNftKernelIncremental(t *testing.T) {
	if os.Getenv("NET_MERGE_NFT_TEST") != "1" {
		t.Skip("opt-in kernel integration test")
	}
	if os.Getenv("NET_MERGE_NFT_STAGE") != "child" {
		for _, tool := range []string{"ip", "nft"} {
			if _, err := exec.LookPath(tool); err != nil {
				t.Fatal(err)
			}
		}
		original, err := os.Open("/proc/self/ns/net")
		if err != nil {
			t.Fatal(err)
		}
		defer original.Close()
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(self, "-test.v", "-test.run=^TestNftKernelIncremental$")
		cmd.ExtraFiles = []*os.File{original}
		cmd.Env = append(os.Environ(), "NET_MERGE_NFT_STAGE=child")
		cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNET}
		if os.Geteuid() != 0 {
			cmd.SysProcAttr.Cloneflags |= syscall.CLONE_NEWUSER
			cmd.SysProcAttr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}
			cmd.SysProcAttr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}
			cmd.SysProcAttr.GidMappingsEnableSetgroups = false
		}
		out, err := cmd.CombinedOutput()
		t.Logf("%s", out)
		if err != nil {
			t.Fatalf("isolated test: %v", err)
		}
		return
	}
	// Independent guard against starting the helper directly on a router.
	// Check fd is the *parent's* network namespace, not just a different inode.
	original, err := os.Stat("/proc/self/fd/3")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := os.Stat("/proc/" + strconv.Itoa(os.Getppid()) + "/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	this, err := os.Stat("/proc/self/ns/net")
	if err != nil || !os.SameFile(original, parent) || os.SameFile(original, this) {
		t.Fatal("refusing to run outside a verified new network namespace")
	}
	ifbs, err := net.Interfaces()
	if err != nil || len(ifbs) != 1 || ifbs[0].Name != "lo" {
		t.Fatalf("expected only loopback: links=%v err=%v", ifbs, err)
	}
	run := func(name string, args ...string) []byte {
		t.Helper()
		b, e := command("", name, args...)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	run("ip", "link", "set", "lo", "up")
	run("ip", "address", "add", "198.18.0.42/32", "dev", "lo")
	c := Config{Manual: true, Failover: true, UDPMax: 32, UDPTimeout: 30}
	a := &Link{Policy: Policy{ID: 1, Priority: 1, Weight: 1, Limit: [2]float64{0, 64 * 1024}}, Paths: [2]Path{{Index: 1, Dev: "lo"}}, Health: [2]Health{{Live: true}}}
	b := &Link{Policy: Policy{ID: 2, Priority: 2, Weight: 1}, Paths: [2]Path{{Index: 2, Dev: "wan_test"}}, Health: [2]Health{{Live: true}}}
	topo := Topology{LAN: []string{"lan_test"}, Links: []*Link{a, b}}
	var fw Firewall
	sync := func() {
		t.Helper()
		if err := fw.sync(c, topo); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	// Counters belong only to this disposable test namespace. Keeping the
	// post-drop counter alive also detects replacement of the whole owned table.
	if err := nft(`add table inet qa_observe
add chain inet qa_observe pre_cap { type filter hook postrouting priority -146; policy accept; }
add counter inet qa_observe offered
add counter inet qa_observe backup
add counter inet qa_observe unmarked
add rule inet qa_observe pre_cap ip daddr 198.18.0.42 udp dport 34219 ct mark 0x4e4d0001 counter name offered
add rule inet qa_observe pre_cap ip daddr 198.18.0.42 udp dport 34219 ct mark 0x4e4d0002 counter name backup
add rule inet qa_observe pre_cap ip daddr 198.18.0.42 udp dport 34219 ct mark 0 counter name unmarked
add counter inet net_merge qa_admitted
add rule inet net_merge caps ip daddr 198.18.0.42 udp dport 34219 ct mark 0x4e4d0001 counter name qa_admitted
`); err != nil {
		t.Fatal(err)
	}
	count := func(table, name string) uint64 {
		t.Helper()
		raw := run("nft", "-j", "list", "counter", "inet", table, name)
		var data struct {
			Nftables []struct {
				Counter *struct {
					Name    string
					Packets uint64
				}
			}
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			t.Fatal(err)
		}
		for _, o := range data.Nftables {
			if o.Counter != nil && o.Counter.Name == name {
				return o.Counter.Packets
			}
		}
		t.Fatalf("missing counter %s in %s", name, raw)
		return 0
	}
	dst := &net.UDPAddr{IP: net.IPv4(198, 18, 0, 42), Port: 34219}
	listener, err := net.ListenUDP("udp4", dst)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	// Hold sockets for the test, so a reopened socket is a genuinely new tuple.
	var sockets []*net.UDPConn
	defer func() {
		for _, s := range sockets {
			s.Close()
		}
	}()
	burst := func(n int) {
		t.Helper()
		s, err := net.DialUDP("udp4", nil, dst)
		if err != nil {
			t.Fatal(err)
		}
		sockets = append(sockets, s)
		payload := make([]byte, 1200)
		for range n {
			if _, err := s.Write(payload); err != nil && !errors.Is(err, syscall.EPERM) {
				t.Fatal(err)
			}
		}
	}
	burst(256)
	offered, admitted := count("qa_observe", "offered"), count("net_merge", "qa_admitted")
	if offered != 256 || admitted == 0 || admitted >= offered {
		t.Fatalf("cap expected to pass some and drop some: offered=%d admitted=%d", offered, admitted)
	}
	// Live->down + sampled UDP gate changes must not reset the cap object
	// or wipe conntrack state. New tuples use backup or no mark respectively.
	a.Health[0].Live = false
	sync()
	burst(1)
	if count("qa_observe", "backup") != 1 {
		t.Fatal("new connection did not move to backup")
	}
	a.Health[0].Live = true
	a.UDP = int64(c.UDPMax)
	sync()
	burst(1)
	if count("qa_observe", "unmarked") != 1 {
		t.Fatal("sampled UDP gate did not close")
	}
	if got := count("net_merge", "qa_admitted"); got != admitted {
		t.Fatalf("cap chain lost/reset test state: %d -> %d", admitted, got)
	}
	a.UDP = 0
	// Force the normal heartbeat transaction without a real eight-second delay.
	fw.last = time.Now().Add(-10 * time.Second)
	sync()
	burst(1)
	if count("qa_observe", "offered") != offered+1 {
		t.Fatal("restored link / open UDP gate did not take new connection")
	}
	// Remove B's *device*, as on USB hot-unplug (not merely a lost probe).
	// Update overlapping local prefixes at the same time. The named sets must
	// implement the new bypass and the active cap/counter on A must survive.
	admittedBefore := count("net_merge", "qa_admitted")
	b.Paths[0] = Path{}
	b.Health[0] = Health{}
	topo.Local[0] = []string{"198.18.0.0/24", "198.18.0.42/32"}
	sync()
	run("nft", "get", "element", "inet", "net_merge", "wan_ifaces", "{", "\"lo\"", "}")
	if count("net_merge", "qa_admitted") != admittedBefore {
		t.Fatal("USB removal reset cap-chain state")
	}
	unmarkedBefore := count("qa_observe", "unmarked")
	burst(1)
	if count("qa_observe", "unmarked") != unmarkedBefore+1 {
		t.Fatal("new local prefix not excluded")
	}
	b.Paths[0] = Path{Index: 3, Dev: "hot_wan"}
	b.Health[0] = Health{Live: true}
	topo.Local[0] = nil
	sync()
	run("nft", "get", "element", "inet", "net_merge", "wan_ifaces", "{", "\"hot_wan\"", "}")
	if count("net_merge", "qa_admitted") != admittedBefore {
		t.Fatal("USB recovery reset cap-chain state")
	}
	markBefore := count("qa_observe", "offered")
	burst(1)
	if count("qa_observe", "offered") != markBefore+1 {
		t.Fatal("withdrawn local prefix still excluded")
	}
	// Drive one bidirectional UDP connection into ESTABLISHED and observe the
	// packet mark *after* the output hook. A stored ct mark alone does not
	// show either restoring or correctly bypassing it for an existing flow.
	a.Limit = [2]float64{}
	sync()
	if err := nft(`add chain inet qa_observe out_mark { type filter hook output priority -144; policy accept; }
add counter inet qa_observe restored
add counter inet qa_observe bypassed
add rule inet qa_observe out_mark udp dport 34220 ct direction original ct state established ct mark 0x4e4d0001 meta mark 0x4e4d0001 counter name restored
add rule inet qa_observe out_mark udp dport 34220 ct direction original ct state established ct mark 0x4e4d0001 meta mark 0 counter name bypassed
`); err != nil {
		t.Fatal(err)
	}
	endpoint := &net.UDPAddr{IP: dst.IP, Port: 34220}
	srv, err := net.ListenUDP("udp4", endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	client, err := net.DialUDP("udp4", nil, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	end := time.Now().Add(5 * time.Second)
	_ = srv.SetDeadline(end)
	_ = client.SetDeadline(end)
	send := func() {
		t.Helper()
		if _, err := client.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	send()
	var msg [1]byte
	_, peer, err := srv.ReadFromUDP(msg[:])
	if err != nil {
		t.Fatal(err)
	}
	if _, err = srv.WriteToUDP(msg[:], peer); err != nil {
		t.Fatal(err)
	}
	if _, err = client.Read(msg[:]); err != nil {
		t.Fatal(err)
	}
	send()
	if count("qa_observe", "restored") != 1 {
		t.Fatal("established mark not restored")
	}
	topo.Local[0] = []string{"198.18.0.42/32"}
	sync()
	send()
	if count("qa_observe", "bypassed") != 1 {
		t.Fatal("new local prefix did not bypass existing flow")
	}
	topo.Local[0] = nil
	a.Health[0].Live = false
	sync()
	send()
	if count("qa_observe", "bypassed") != 2 {
		t.Fatal("inactive WAN restored an established mark")
	}
	a.Health[0].Live = true
	sync()
	send()
	if count("qa_observe", "restored") != 2 {
		t.Fatal("restoration did not recover")
	}
	if err := fw.remove(); err != nil {
		t.Fatal(err)
	}
	if count("qa_observe", "backup") != 1 {
		t.Fatal("cleanup modified a foreign table")
	}
}
