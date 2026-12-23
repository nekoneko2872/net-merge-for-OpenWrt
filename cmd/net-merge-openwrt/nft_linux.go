package main

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const table = "inet net_merge"
const owner = "managed_by_net_merge_v1"
const bucketCount = 1024

func shares(c Config, t Topology, game bool) []int {
	p := 256
	live := 0
	for _, l := range t.Links {
		if l.Health[0].Live || !c.Failover {
			p = min(p, l.Priority)
		}
		if l.Health[0].Live {
			live++
		}
	}
	out := make([]int, len(t.Links))
	if live == 0 {
		return out
	}
	if c.Pause && live < 2 {
		for _, l := range t.Links {
			if l.Health[0].Live && (!c.Failover || l.Paths[0].Index == t.Default) {
				return out
			}
		}
	}
	vals := make([]float64, len(out))
	total := 0.
	best := -1
	for i, l := range t.Links {
		if !l.Health[0].Live || l.Priority != p {
			continue
		}
		v := float64(l.Weight)
		if game {
			v = l.Score.Game
		} else if !c.Manual {
			v *= l.Score.Weight
		}
		vals[i] = max(v, 1e-9)
		total += vals[i]
		if best < 0 || vals[i] > vals[best] {
			best = i
		}
	}
	if best < 0 {
		return out
	}
	if game {
		out[best] = bucketCount
		return out
	}
	n := 0
	for i, v := range vals {
		if v > 0 {
			out[i] = max(1, int(math.Round(v*bucketCount/total)))
			n += out[i]
		}
	}
	out[best] += bucketCount - n
	return out
}
func picker(t Topology, weights []int) string {
	parts := []string{}
	lo := 0
	for i, n := range weights {
		if n == 0 {
			continue
		}
		if n == bucketCount {
			return fmt.Sprintf("ct mark set 0x%x", t.Links[i].mark())
		}
		span := fmt.Sprint(lo)
		if n > 1 {
			span = fmt.Sprintf("%d-%d", lo, lo+n-1)
		}
		parts = append(parts, fmt.Sprintf("%s : 0x%x", span, t.Links[i].mark()))
		lo += n
	}
	if lo == 0 {
		return "return"
	}
	return "ct mark set numgen random mod 1024 map { " + strings.Join(parts, ", ") + " }"
}

// Network membership is mutable, unlike the cap and connlimit expressions.
type members struct {
	local [2][]string
	lan   []string
	wans  [][2]string
}

func devices(l *Link) (dev [2]string) {
	for f, p := range l.Paths {
		if p.Index != 0 && (f == 0 || p.Dev != dev[0]) {
			dev[f] = p.Dev
		}
	}
	return
}

func membersFor(t Topology) members {
	m := members{lan: slices.Clone(t.LAN), local: [2][]string{slices.Clone(t.Local[0]), slices.Clone(t.Local[1])}, wans: make([][2]string, len(t.Links))}
	for i, l := range t.Links {
		m.wans[i] = devices(l)
	}
	return m
}

func (m members) matches(t Topology) bool {
	if !slices.Equal(m.lan, t.LAN) || !slices.Equal(m.local[0], t.Local[0]) || !slices.Equal(m.local[1], t.Local[1]) || len(m.wans) != len(t.Links) {
		return false
	}
	for i, l := range t.Links {
		if m.wans[i] != devices(l) {
			return false
		}
	}
	return true
}

func (m members) wanElements() string {
	var names []string
	for _, pair := range m.wans {
		for _, d := range pair {
			if d != "" {
				names = append(names, d)
			}
		}
	}
	slices.Sort(names)
	return ifnames(slices.Compact(names))
}

func ifnames(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return "\"" + strings.Join(names, "\", \"") + "\""
}

func (m members) delta(old members) string {
	var b strings.Builder
	change := func(name, elements string) {
		fmt.Fprintf(&b, "flush set %s %s\n", table, name)
		if elements != "" {
			fmt.Fprintf(&b, "add element %s %s { %s }\n", table, name, elements)
		}
	}
	if !slices.Equal(m.lan, old.lan) {
		change("lan_ifaces", ifnames(m.lan))
	}
	if !slices.Equal(m.wans, old.wans) {
		if a, z := m.wanElements(), old.wanElements(); a != z {
			change("wan_ifaces", a)
		}
	}
	for f, name := range []string{"local4", "local6"} {
		if !slices.Equal(m.local[f], old.local[f]) {
			change(name, strings.Join(m.local[f], ", "))
		}
	}
	return b.String()
}

// allocation is a detached snapshot. Never compare a new measurement against
// the previous *proposal*: a succession of small changes must accumulate
// against the distribution the kernel actually uses.
type selectorLink struct {
	mark                    uint32
	key                     string
	weight, priority, index int
	live                    bool
}
type allocation struct {
	split, game                       []int
	links                             []selectorLink
	gameClients                       string
	defaultIf                         int
	manual, pause, failover, gameMode bool
}

func allocationFor(c Config, t Topology) allocation {
	a := allocation{split: shares(c, t, false), defaultIf: t.Default, manual: c.Manual,
		pause: c.Pause, failover: c.Failover, gameMode: c.Game, links: make([]selectorLink, len(t.Links))}
	for i, l := range t.Links {
		a.links[i] = selectorLink{l.mark(), l.Key, l.Weight, l.Priority, l.Paths[0].Index, l.Health[0].Live}
	}
	if c.Game {
		a.game = shares(c, t, true)
		a.gameClients = strings.Join(c.GameClients, ", ")
	}
	return a
}

func (a allocation) reuse(old allocation) bool {
	if a.defaultIf != old.defaultIf || a.manual != old.manual || a.pause != old.pause ||
		a.failover != old.failover || a.gameMode != old.gameMode || a.gameClients != old.gameClients ||
		!slices.Equal(a.links, old.links) || !slices.Equal(a.game, old.game) || len(a.split) != len(old.split) {
		return false
	}
	// Bound total probability mass moved, not each of up to 16 differences.
	// Moving 10 of 1024 buckets is 0.977 percentage points. A newly recruited
	// or withdrawn WAN must never be held, even if its share is one bucket.
	moved := 0
	for i, n := range a.split {
		prev := old.split[i]
		if (prev == 0) != (n == 0) || (a.manual && prev != n) {
			return false
		}
		if n > prev {
			moved += n - prev
		}
	}
	return moved <= bucketCount/100
}

func (a allocation) publish(t Topology) {
	for i, l := range t.Links {
		l.Share, l.GameShare = a.split[i], 0
		if a.gameMode {
			l.GameShare = a.game[i]
		}
	}
}

func (a allocation) render(t Topology) string {
	var b strings.Builder
	fmt.Fprintln(&b, "flush chain", table, "select4")
	if a.gameMode {
		pick := picker(t, a.game)
		if pick != "return" {
			client := ""
			if a.gameClients != "" {
				client = "ip saddr { " + a.gameClients + " } "
			}
			fmt.Fprintf(&b, "add rule %s select4 %smeta l4proto udp %s return\n", table, client, pick)
		}
	}
	fmt.Fprintf(&b, "add rule %s select4 %s\n", table, picker(t, a.split))
	return b.String()
}

type features struct {
	connlimit, timeout bool
}

// Keep health-driven changes out of the base table: replacing it also resets
// stateful limit/connlimit expressions for otherwise healthy WANs.
type livePolicy struct {
	route    [2]string // ct marks eligible for restoration, by IP family
	blockUDP bool      // sampled admission cap; the kernel connlimit remains active
	select6  string    // ordered prefix rules; the first matching live WAN wins
}

func livePolicyFor(c Config, t Topology) livePolicy {
	var policy livePolicy
	var allowed [2][]string
	var v6 strings.Builder
	var udp int64
	for _, l := range t.Links {
		udp += l.UDP
		for f, path := range l.Paths {
			if path.Index != 0 && (l.Health[f].Live || !c.Failover) {
				allowed[f] = append(allowed[f], fmt.Sprintf("0x%x", l.mark()))
			}
		}
		if c.IPv6 && l.Health[1].Live && len(l.Paths[1].Sources) != 0 {
			fmt.Fprintf(&v6, "add rule %s select6 ip6 saddr { %s } ct mark set 0x%x return\n",
				table, strings.Join(l.Paths[1].Sources, ", "), l.mark())
		}
	}
	for f := range allowed {
		policy.route[f] = strings.Join(allowed[f], ", ")
	}
	policy.blockUDP = udp >= int64(c.UDPMax)
	policy.select6 = v6.String()
	return policy
}

// Return just the changed objects, in one nft -f transaction together with
// the IPv4 picker and heartbeat. Each named mark set holds at most maxLinks.
func (p livePolicy) delta(old livePolicy) string {
	var b strings.Builder
	set := func(name, elements string) {
		fmt.Fprintf(&b, "flush set %s %s\n", table, name)
		if elements != "" {
			fmt.Fprintf(&b, "add element %s %s { %s }\n", table, name, elements)
		}
	}
	if p.blockUDP != old.blockUDP {
		elements := ""
		if p.blockUDP {
			elements = "udp"
		}
		set("blocked_l4", elements)
	}
	for f, name := range [2]string{"route4", "route6"} {
		if p.route[f] != old.route[f] {
			set(name, p.route[f])
		}
	}
	if p.select6 != old.select6 {
		fmt.Fprintf(&b, "flush chain %s select6\n%s", table, p.select6)
	}
	return b.String()
}

func rules(c Config, t Topology, f features) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("table %s {", table)
	line(" chain %s { }", owner)
	line(" set alive { type nf_proto; flags timeout; timeout 24s; elements = { ipv4, ipv6 }; }")
	if f.timeout {
		line(" ct timeout udp4 { protocol udp; l3proto ip; policy = { unreplied : %d, replied : %d }; }", min(30, c.UDPTimeout), c.UDPTimeout)
	}
	line(" set lan_ifaces { type ifname; }")
	line(" set wan_ifaces { type ifname; }")
	// Connected prefixes can overlap (for example, a /128 within a /64).
	line(" set local4 { type ipv4_addr; flags interval; auto-merge; }")
	line(" set local6 { type ipv6_addr; flags interval; auto-merge; }")
	line(" set blocked_l4 { type inet_proto; }")
	line(" set route4 { type mark; }")
	line(" set route6 { type mark; }")
	line(" chain select4 { }")
	if c.IPv6 {
		line(" chain select6 { }")
	}
	// Both the established fast path and newly classified flows restore from
	// the current per-family eligibility set (never just a mark prefix).
	line(" chain restore_mark {")
	line("  meta nfproto ipv4 ct mark @route4 meta mark set ct mark")
	line("  meta nfproto ipv6 ct mark @route6 meta mark set ct mark")
	line(" }")
	line(" chain steer {")
	line("  ct direction reply return")
	line("  meta mark != 0 return")
	line("  meta l4proto != { tcp, udp } return")
	line("  ip daddr @local4 return")
	line("  ip6 daddr @local6 return")
	line("  ip daddr { 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, 224.0.0.0/3 } return")
	line("  ip6 daddr != 2000::/3 return")
	line("  udp dport { 53, 67, 68, 546, 547, 5353, 5355 } return")
	line("  tcp dport { 22, 53 } return")
	// Keep every per-packet exclusion above this dispatch: local routes and
	// packet marks can change during an established connection. goto returns
	// to the caller of steer without entering the new-flow admission path.
	line("  ct state established goto restore_mark")
	line("  ct state { invalid, untracked } return")
	line("  ct mark 0 meta l4proto @blocked_l4 return")
	// Bound admission within a sampling interval. Excess UDP stays on the
	// normal route and remains subject to the existing firewall.
	if f.connlimit {
		line("  meta l4proto udp ct state new ct mark 0 ct count over %d return", c.UDPMax)
	}
	line("  meta nfproto ipv4 ct state new ct mark 0 jump select4")
	if c.IPv6 {
		line("  meta nfproto ipv6 ct state new ct mark 0 jump select6")
	}
	line("  jump restore_mark")
	if f.timeout {
		line("  meta nfproto ipv4 meta l4proto udp ct state new meta mark & 0xffffff00 == 0x4e4d0000 ct timeout set \"udp4\"")
	}
	line(" }")
	line(" chain ingress { type filter hook prerouting priority -145; policy accept;")
	line("  iifname @lan_ifaces meta nfproto @alive jump steer")
	line(" }")
	line(" chain local_out { type route hook output priority -145; policy accept;")
	line("  oifname @wan_ifaces meta nfproto @alive jump steer")
	line(" }")
	line(" chain caps { type filter hook postrouting priority -145; policy accept;")
	for _, l := range t.Links {
		for d, limit := range l.Limit {
			if limit <= 0 {
				continue
			}
			dir := []string{"reply", "original"}[d]
			line("  meta nfproto @alive ct mark 0x%x ct direction %s limit rate over %d bytes/second burst %d kbytes drop", l.mark(), dir, int(limit), max(16, int(limit/20000)))
		}
	}
	line(" }")
	line("}")
	return b.String()
}

// A detached snapshot of the inputs to rules; Links and Paths are mutated in
// place by the controller. Compare fields, not the formatted table, on ticks.
type ruleLink struct {
	mark  uint32
	limit [2]float64
}

func ruleLinkFor(l *Link) ruleLink { return ruleLink{mark: l.mark(), limit: l.Limit} }

type basePolicy struct {
	ipv6            bool
	udpMax, timeout int
	links           []ruleLink
}

func basePolicyFor(c Config, t Topology) basePolicy {
	p := basePolicy{ipv6: c.IPv6, udpMax: c.UDPMax, timeout: c.UDPTimeout,
		links: make([]ruleLink, len(t.Links))}
	for i, l := range t.Links {
		p.links[i] = ruleLinkFor(l)
	}
	return p
}
func (p *basePolicy) matches(c Config, t Topology) bool {
	if p.ipv6 != c.IPv6 || p.udpMax != c.UDPMax || p.timeout != c.UDPTimeout ||
		len(p.links) != len(t.Links) {
		return false
	}
	for i, l := range t.Links {
		if p.links[i] != ruleLinkFor(l) {
			return false
		}
	}
	return true
}

type Firewall struct {
	body, pick string
	selected   allocation
	live       livePolicy
	base       basePolicy
	members    members
	last       time.Time
	features
}

func nft(script string) error { _, e := command(script, "nft", "-f", "-"); return e }
func tableExists() (bool, error) {
	out, e := command("", "nft", "list", "tables")
	if e != nil {
		return false, e
	}
	for _, s := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(s) == "table "+table {
			if _, e = command("", "nft", "list", "chain", "inet", "net_merge", owner); e != nil {
				return false, fmt.Errorf("foreign nft table net_merge")
			}
			return true, nil
		}
	}
	return false, nil
}
func (fw *Firewall) remove() error {
	exists, e := tableExists()
	if e != nil {
		return e
	}
	if exists {
		if e = nft("delete table " + table + "\n"); e != nil {
			return e
		}
	}
	fw.body = ""
	fw.pick = ""
	fw.selected = allocation{}
	fw.live = livePolicy{}
	fw.base = basePolicy{}
	fw.members = members{}
	return nil
}

// Each nft batch is atomic. Try the actual rules, preserving either feature
// independently, and cache only the combination the kernel accepted.
func (fw *Firewall) install(c Config, t Topology, prefix string, run func(string) error) error {
	var err error
	a := allocationFor(c, t)
	pick := a.render(t)
	live := livePolicyFor(c, t)
	m := membersFor(t)
	initialize := m.delta(members{}) + live.delta(livePolicy{})
	for _, f := range []features{{true, true}, {false, true}, {true, false}, {}} {
		if fw.body != "" && (f.connlimit && !fw.connlimit || f.timeout && !fw.timeout) {
			continue
		}
		body := rules(c, t, f)
		if err = run(prefix + body + initialize + pick); err == nil {
			fw.features, fw.body, fw.pick, fw.last, fw.live = f, body, pick, time.Now(), live
			fw.base = basePolicyFor(c, t)
			fw.members, fw.selected = m, a
			a.publish(t)
			return nil
		}
	}
	return err
}

func (fw *Firewall) sync(c Config, t Topology) error {
	script := ""
	if fw.body == "" || !fw.base.matches(c, t) {
		exists, e := tableExists()
		if e != nil {
			return e
		}
		if exists {
			script = "delete table " + table + "\n"
		}
		return fw.install(c, t, script, nft)
	}
	return fw.refreshTopology(c, t, time.Now(), nft)
}

// Snapshot membership only on a topology change; do not re-render or clone
// prefix lists on every controller tick. Advance the cache only after commit.
func (fw *Firewall) refreshTopology(c Config, t Topology, now time.Time, run func(string) error) error {
	next := fw.members
	delta := ""
	membershipChanged := !next.matches(t)
	if membershipChanged {
		next = membersFor(t)
		delta = next.delta(fw.members)
	}
	live := livePolicyFor(c, t)
	a := allocationFor(c, t)
	pick := fw.pick
	if membershipChanged || live != fw.live || !a.reuse(fw.selected) {
		pick = a.render(t)
	} else {
		a = fw.selected
	}
	if err := fw.applyDelta(pick, live, now, run, delta); err != nil {
		return err
	}
	fw.members, fw.selected = next, a
	a.publish(t)
	return nil
}

func (fw *Firewall) applyDelta(pick string, live livePolicy, now time.Time, run func(string) error, membershipDelta string) error {
	heartbeat := now.Sub(fw.last) > 8*time.Second
	script := membershipDelta + live.delta(fw.live)
	if heartbeat {
		script += "flush set " + table + " alive\nadd element " + table + " alive { ipv4, ipv6 }\n"
	}
	if fw.pick != pick {
		script += pick
	}
	if script == "" {
		return nil
	}
	if err := run(script); err != nil {
		// Force the next sync to re-check table ownership and re-install.
		fw.body = ""
		return err
	}
	// Unrelated set updates must never postpone the 24-second watchdog.
	if heartbeat {
		fw.last = now
	}
	fw.pick, fw.live = pick, live
	return nil
}
