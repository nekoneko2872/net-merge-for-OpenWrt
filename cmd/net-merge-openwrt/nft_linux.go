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
func quoted(names []string) string { return "{ \"" + strings.Join(names, "\", \"") + "\" }" }

func choices(c Config, t Topology) string {
	var b strings.Builder
	split := shares(c, t, false)
	for i, l := range t.Links {
		l.Share = split[i]
		l.GameShare = 0
	}
	fmt.Fprintln(&b, "flush chain", table, "select4")
	if c.Game {
		game := shares(c, t, true)
		for i, l := range t.Links {
			l.GameShare = game[i]
		}
		pick := picker(t, game)
		if pick != "return" {
			client := ""
			if len(c.GameClients) > 0 {
				client = "ip saddr { " + strings.Join(c.GameClients, ", ") + " } "
			}
			fmt.Fprintf(&b, "add rule %s select4 %smeta l4proto udp %s return\n", table, client, pick)
		}
	}
	fmt.Fprintf(&b, "add rule %s select4 %s\n", table, picker(t, split))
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
	line(" set blocked_l4 { type inet_proto; }")
	line(" set route4 { type mark; }")
	line(" set route6 { type mark; }")
	line(" chain select4 { }")
	if c.IPv6 {
		line(" chain select6 { }")
	}
	line(" chain steer {")
	line("  ct direction reply return")
	line("  meta mark != 0 return")
	line("  meta l4proto != { tcp, udp } return")
	for f, nets := range t.Local {
		for _, prefix := range nets {
			line("  %s daddr %s return", []string{"ip", "ip6"}[f], prefix)
		}
	}
	line("  ip daddr { 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, 224.0.0.0/3 } return")
	line("  ip6 daddr != 2000::/3 return")
	line("  udp dport { 53, 67, 68, 546, 547, 5353, 5355 } return")
	line("  tcp dport { 22, 53 } return")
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
	line("  meta nfproto ipv4 ct mark @route4 meta mark set ct mark")
	line("  meta nfproto ipv6 ct mark @route6 meta mark set ct mark")
	if f.timeout {
		line("  meta nfproto ipv4 meta l4proto udp ct state new meta mark & 0xffffff00 == 0x4e4d0000 ct timeout set \"udp4\"")
	}
	line(" }")
	line(" chain ingress { type filter hook prerouting priority -145; policy accept;")
	if len(t.LAN) > 0 {
		line("  iifname %s meta nfproto @alive jump steer", quoted(t.LAN))
	}
	line(" }")
	var wan []string
	for _, l := range t.Links {
		for _, name := range ruleLinkFor(l).dev {
			if name != "" {
				wan = append(wan, name)
			}
		}
	}
	line(" chain local_out { type route hook output priority -145; policy accept;")
	if len(wan) > 0 {
		line("  oifname %s meta nfproto @alive jump steer", quoted(wan))
	}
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
	dev   [2]string
	limit [2]float64
}

func ruleLinkFor(l *Link) ruleLink {
	out := ruleLink{mark: l.mark(), limit: l.Limit}
	for f, p := range l.Paths {
		if p.Index != 0 && (f == 0 || p.Dev != l.Paths[0].Dev) {
			out.dev[f] = p.Dev
		}
	}
	return out
}

type basePolicy struct {
	ipv6            bool
	udpMax, timeout int
	local           [2][]string
	lan             []string
	links           []ruleLink
}

func basePolicyFor(c Config, t Topology) basePolicy {
	p := basePolicy{ipv6: c.IPv6, udpMax: c.UDPMax, timeout: c.UDPTimeout,
		local: [2][]string{slices.Clone(t.Local[0]), slices.Clone(t.Local[1])},
		lan:   slices.Clone(t.LAN), links: make([]ruleLink, len(t.Links))}
	for i, l := range t.Links {
		p.links[i] = ruleLinkFor(l)
	}
	return p
}
func (p *basePolicy) matches(c Config, t Topology) bool {
	if p.ipv6 != c.IPv6 || p.udpMax != c.UDPMax || p.timeout != c.UDPTimeout ||
		!slices.Equal(p.lan, t.LAN) || !slices.Equal(p.local[0], t.Local[0]) ||
		!slices.Equal(p.local[1], t.Local[1]) || len(p.links) != len(t.Links) {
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
	live       livePolicy
	base       basePolicy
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
	fw.live = livePolicy{}
	fw.base = basePolicy{}
	return nil
}

// Each nft batch is atomic. Try the actual rules, preserving either feature
// independently, and cache only the combination the kernel accepted.
func (fw *Firewall) install(c Config, t Topology, prefix, pick string, run func(string) error) error {
	var err error
	live := livePolicyFor(c, t)
	initialize := live.delta(livePolicy{})
	for _, f := range []features{{true, true}, {false, true}, {true, false}, {}} {
		if fw.body != "" && (f.connlimit && !fw.connlimit || f.timeout && !fw.timeout) {
			continue
		}
		body := rules(c, t, f)
		if err = run(prefix + body + initialize + pick); err == nil {
			fw.features, fw.body, fw.pick, fw.last, fw.live = f, body, pick, time.Now(), live
			fw.base = basePolicyFor(c, t)
			return nil
		}
	}
	return err
}

func (fw *Firewall) sync(c Config, t Topology) error {
	pick := choices(c, t)
	script := ""
	if fw.body == "" || !fw.base.matches(c, t) {
		exists, e := tableExists()
		if e != nil {
			return e
		}
		if exists {
			script = "delete table " + table + "\n"
		}
		return fw.install(c, t, script, pick, nft)
	}
	return fw.refresh(pick, livePolicyFor(c, t), time.Now(), nft)
}

func (fw *Firewall) refresh(pick string, live livePolicy, now time.Time, run func(string) error) error {
	heartbeat := now.Sub(fw.last) > 8*time.Second
	script := live.delta(fw.live)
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
