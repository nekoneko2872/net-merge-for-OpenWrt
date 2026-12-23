package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"net-merge/internal/engine"
)

const runDir = "/var/run/net-merge"
const learnFile = "/etc/net-merge/learning.json"
const maxLinks = 16
const tag = 0x4e4d0000
const reservedMask = 0xffffff00
const routeBase = 27400
const protocol = 197

type Config struct {
	Enabled, Manual, Game, Pause, IPv6, Failover bool
	Interval, Misses, MTU, UDPMax, UDPTimeout    int
	LAN, GameClients                             []string
	Probe, Alternate, Probe6, Server             string
	WAN                                          []Policy
}
type Policy struct {
	ID                       int
	Name, V6, Profile, Probe string
	Weight, Priority         int
	Measure                  bool
	Limit                    [2]float64
}

func (p Policy) mark() uint32 { return tag + uint32(p.ID) }
func (p Policy) table() int   { return routeBase + p.ID }

type Address struct {
	Address   string
	Mask      int
	Preferred *int64
	Valid     *int64
}
type delegatedPrefix struct {
	Address
	Assigned map[string]Address
}
type Route struct {
	Target, Nexthop, Source string
	Mask                    int
}
type Interface struct {
	Name      string `json:"interface"`
	Up        bool
	Device    string            `json:"l3_device"`
	V4        []Address         `json:"ipv4-address"`
	V6        []Address         `json:"ipv6-address"`
	Delegated []delegatedPrefix `json:"ipv6-prefix"`
	Routes    []Route           `json:"route"`
}
type Path struct {
	Dev, IP, GW string
	Index       int
	Sources     []string
}
type Link struct {
	Policy
	Key              string
	Paths            [2]Path
	Health           [2]Health
	Rate, Base       [2]float64
	Total            [2]uint64
	Sampled          time.Time
	Score            engine.KernelScore
	Connections, UDP int64
	Share, GameShare int
}
type Health struct {
	alternateNext           bool
	Live                    bool
	Missed                  int
	RTT, Jitter, LastRawRTT time.Duration
	Next, Last              time.Time
}
type Topology struct {
	Default int
	Local   [2][]string
	LAN     []string
	Links   []*Link
}

func command(input, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w %.160s", name, err, stderr.String())
	}
	return out, nil
}
func ubus(object, method, data string, value any) error {
	b, e := command("", "ubus", "call", object, method, data)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, value)
}
func validName(s string) bool {
	return len(s) > 0 && len(s) <= 32 && strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-.") == ""
}
func validTarget(s string, v6 bool) bool {
	a, e := netip.ParseAddrPort(s)
	return e == nil && a.Port() != 0 && a.Addr().Is6() == v6 && a.Addr().IsGlobalUnicast() && !a.Addr().Is4In6()
}

type options map[string]any

func (o options) str(k, def string) string {
	if v, ok := o[k].(string); ok && v != "" {
		return v
	}
	return def
}
func config() (c Config, err error) {
	var v struct{ Values map[string]options }
	if err = ubus("uci", "get", `{"config":"net-merge"}`, &v); err != nil {
		return
	}
	return parseConfig(v.Values)
}
func parseConfig(values map[string]options) (c Config, err error) {
	read := func(o options, key string, def, lo, hi int) int {
		n, e := strconv.Atoi(o.str(key, strconv.Itoa(def)))
		if e != nil || n < lo || n > hi {
			err = fmt.Errorf("invalid %s", key)
		}
		return n
	}
	g := values["main"]
	if g.str(".type", "") != "global" {
		return c, errors.New("missing main config")
	}
	flag := func(k string, d int) bool { return read(g, k, d, 0, 1) == 1 }
	c.Enabled = flag("enabled", 0)
	c.Game = flag("game", 0)
	c.GameClients = strings.Fields(g.str("game_clients", ""))
	if len(c.GameClients) > 32 {
		return c, errors.New("at most 32 game client addresses")
	}
	for i, raw := range c.GameClients {
		ip, e := netip.ParseAddr(raw)
		if e != nil || !ip.Is4() || !ip.IsGlobalUnicast() {
			return c, fmt.Errorf("invalid game client IPv4 address: %s", raw)
		}
		c.GameClients[i] = ip.String()
	}
	sort.Strings(c.GameClients)
	c.GameClients = slices.Compact(c.GameClients)
	c.Pause = flag("auto_pause", 0)
	c.IPv6 = flag("ipv6", 0)
	c.Failover = flag("failover", 1)
	c.Manual = g.str("mode", "auto") == "manual"
	c.Interval = read(g, "interval", 5, 2, 60)
	c.Misses = read(g, "misses", 3, 1, 8)
	c.MTU = read(g, "mtu", 0, 0, 9000)
	c.UDPMax = read(g, "udp_max", 2048, 16, 65535)
	c.UDPTimeout = read(g, "udp_timeout", 60, 10, 600)
	if c.MTU != 0 && c.MTU < 1280 {
		err = errors.New("MTU below 1280")
	}
	c.LAN = strings.Fields(g.str("lan", "lan"))
	for _, n := range c.LAN {
		if !validName(n) {
			err = errors.New("invalid LAN")
		}
	}
	c.Probe = g.str("probe", "1.1.1.1:443")
	c.Alternate = g.str("alternate", "8.8.8.8:443")
	c.Probe6 = g.str("probe6", "[2606:4700:4700::1111]:443")
	c.Server = g.str("server", "")
	if !validTarget(c.Probe, false) || !validTarget(c.Alternate, false) || !validTarget(c.Probe6, true) || c.Server != "" && !validTarget(c.Server, false) {
		err = errors.New("invalid probe or measurement address")
	}
	ids := map[int]bool{}
	names := map[string]bool{}
	for _, o := range values {
		if o.str(".type", "") != "uplink" || read(o, "enabled", 1, 0, 1) == 0 {
			continue
		}
		p := Policy{ID: read(o, "slot", 0, 1, maxLinks), Name: o.str("network", ""), V6: o.str("network6", ""), Profile: o.str("profile", ""), Probe: o.str("probe", ""), Weight: read(o, "weight", 1, 1, 1000), Priority: read(o, "priority", 1, 1, 255)}
		if !validName(p.Name) || p.V6 != "" && !validName(p.V6) || p.Profile != "" && !validName(p.Profile) || p.Probe != "" && !validTarget(p.Probe, false) || ids[p.ID] || names[p.Name] {
			return c, errors.New("invalid or duplicate uplink")
		}
		for _, n := range c.LAN {
			if p.Name == n || p.V6 == n {
				return c, errors.New("LAN cannot be an uplink")
			}
		}
		for d, k := range []string{"down", "up"} {
			p.Limit[d] = float64(read(o, k, 0, 0, 100000)) * 125000
		}
		p.Measure = read(o, "measure", 1, 0, 1) == 1
		ids[p.ID] = true
		names[p.Name] = true
		c.WAN = append(c.WAN, p)
	}
	sort.Slice(c.WAN, func(i, j int) bool { return c.WAN[i].ID < c.WAN[j].ID })
	return
}

func path(n Interface, f int, pdSource func([]delegatedPrefix, func(netip.Addr) bool) netip.Addr) Path {
	if !n.Up || !validName(n.Device) {
		return Path{}
	}
	dev, e := net.InterfaceByName(n.Device)
	if e != nil || dev.Flags&net.FlagUp == 0 || dev.Flags&net.FlagLoopback != 0 {
		return Path{}
	}
	return pathOnDevice(n, f, dev.Index, pdSource)
}

// Device lookup is separate so a synthetic netifd dump can exercise the actual
// address / prefix / default-route selection without configuring the host.
func pathOnDevice(n Interface, f, index int, pdSource func([]delegatedPrefix, func(netip.Addr) bool) netip.Addr) Path {
	p := Path{Dev: n.Device, Index: index}
	addrs := n.V4
	if f == 1 {
		addrs = n.V6
	}
	var sources []netip.Prefix
	var probeIP netip.Addr
	for _, ip := range addrs {
		a, e := netip.ParseAddr(ip.Address)
		if e != nil || !a.IsGlobalUnicast() || a.Is6() != (f == 1) || a.Is4In6() || a.Zone() != "" {
			continue
		}
		if f == 1 {
			if !global6(a) || !ip.valid() {
				continue
			}
			sources = append(sources, netip.PrefixFrom(a, 128))
			if !ip.preferred() {
				continue
			}
		}
		if !probeIP.IsValid() || f == 1 && a.Compare(probeIP) < 0 {
			if gw, ok := defaultGateway(n, f, a); ok {
				probeIP = a
				p.GW = gw
			}
		}
	}
	if f == 1 {
		for _, pd := range n.Delegated {
			if prefix, ok := pd.Address.prefix(); ok && pd.valid() {
				sources = append(sources, prefix)
			}
		}
		if !probeIP.IsValid() && len(n.Delegated) > 0 && pdSource != nil {
			probeIP = pdSource(n.Delegated, func(candidate netip.Addr) bool { _, ok := defaultGateway(n, f, candidate); return ok })
			if probeIP.IsValid() {
				var ok bool
				p.GW, ok = defaultGateway(n, f, probeIP)
				if !ok {
					return Path{}
				}
			}
		}
		p.Sources = canonicalSources(sources)
	}
	if !probeIP.IsValid() {
		return Path{}
	}
	p.IP = probeIP.String()
	return p
}

func defaultGateway(n Interface, f int, probeIP netip.Addr) (string, bool) {
	for _, r := range n.Routes {
		if r.Mask != 0 || r.Target != []string{"0.0.0.0", "::"}[f] {
			continue
		}
		if f == 1 && r.Source != "" {
			src, err := netip.ParsePrefix(r.Source)
			if err != nil || !src.Contains(probeIP) {
				continue
			}
		}
		if r.Nexthop != "" && r.Nexthop != r.Target {
			a, e := netip.ParseAddr(r.Nexthop)
			if e != nil || a.Is6() != (f == 1) || a.IsMulticast() {
				continue
			}
			return a.String(), true
		}
		return "", true
	}
	return "", false
}

func topology(c Config) (Topology, error) {
	var dump struct{ Interface []Interface }
	if e := ubus("network.interface", "dump", "{}", &dump); e != nil {
		return Topology{}, snapshotReadError{e}
	}
	if dump.Interface == nil {
		return Topology{}, snapshotReadError{errors.New("netifd dump missing interface array")}
	}
	interfaces := map[string]Interface{}
	for _, n := range dump.Interface {
		interfaces[n.Name] = n
	}
	var t Topology
	seen := map[string]bool{}
	lanNames := map[string]string{}
	for _, name := range c.LAN {
		n := interfaces[name]
		if n.Up && validName(n.Device) {
			lanNames[name] = n.Device
		}
		if n.Up && validName(n.Device) && !seen[n.Device] {
			t.LAN = append(t.LAN, n.Device)
			seen[n.Device] = true
		}
	}
	var pdLocals map[string][]netip.Addr
	pdSource := func(delegations []delegatedPrefix, usable func(netip.Addr) bool) netip.Addr {
		if pdLocals == nil {
			pdLocals = readPDLocals(lanNames)
		}
		return selectPDSource(delegations, pdLocals, usable)
	}
	for _, p := range c.WAN {
		l := &Link{Policy: p}
		l.Paths[0] = path(interfaces[p.Name], 0, nil)
		if c.IPv6 {
			n := p.V6
			if n == "" {
				n = p.Name
			}
			l.Paths[1] = path(interfaces[n], 1, pdSource)
		}
		for i, a := range l.Paths {
			if a.Dev == "" || i == 1 && a.Dev == l.Paths[0].Dev {
				continue
			}
			if seen[a.Dev] {
				return t, fmt.Errorf("shared LAN or WAN device: %s", a.Dev)
			}
			seen[a.Dev] = true
		}
		l.Key = fmt.Sprintf("%s/%s/%s/%s/%s///", p.Name, p.Profile, l.Paths[0].Dev, l.Paths[0].IP, l.Paths[0].GW)
		t.Links = append(t.Links, l)
	}
	return t, localRoutes(&t, c)
}

func atomicWrite(file string, data []byte) error {
	tmp := file + ".new"
	if e := os.WriteFile(tmp, data, 0600); e != nil {
		return e
	}
	return os.Rename(tmp, file)
}
