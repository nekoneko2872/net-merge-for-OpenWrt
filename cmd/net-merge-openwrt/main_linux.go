package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"os/signal"
	"reflect"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"net-merge/internal/engine"
	"net-merge/internal/nics"
	"net-merge/internal/updater"
)

type Controller struct {
	c                              Config
	topo                           Topology
	fw                             Firewall
	counts                         Counts
	probes                         probeSet
	scanned                        time.Time
	snapshot                       snapshotGrace
	sched                          *engine.Scheduler
	samples                        []engine.KernelSample
	scores                         []engine.KernelScore
	last, refresh, write, measured time.Time
	nextLearnCheck, nextStatusTry  time.Time
	statusWriter                   func(string, []byte) error // nil uses atomicWrite
	cpu, idle                      uint64
	log                            []string
	learned                        engine.LearnedBandwidth
	results                        <-chan measurement
	cancel                         context.CancelFunc
}

func (d *Controller) note(msg string) {
	line := time.Now().Format("15:04:05") + " " + msg
	if len(d.log) > 0 && d.log[len(d.log)-1][9:] == msg {
		return
	}
	if len(d.log) >= 32 {
		d.log = d.log[1:]
	}
	d.log = append(d.log, line)
}
func loadLearning() engine.LearnedBandwidth {
	var v engine.LearnedBandwidth
	if st, e := os.Stat(learnFile); e == nil && st.Size() < 65536 {
		if b, e := os.ReadFile(learnFile); e == nil {
			json.Unmarshal(b, &v)
		}
	}
	return v
}

// Bound snapshot exports separately from writes. An idle scheduler may never
// have a dirty snapshot; do not re-export it every two-second sampling tick.
func (d *Controller) learningCheckDue(now time.Time) bool {
	if now.Sub(d.write) < 6*time.Hour || now.Before(d.nextLearnCheck) {
		return false
	}
	d.nextLearnCheck = now.Add(time.Minute)
	return true
}
func (d *Controller) persist() {
	now := time.Now()
	if !d.learningCheckDue(now) {
		return
	}
	data := d.sched.ExportLearning()
	dirty := false
	for _, a := range data.Links {
		for i, b := range a.Capacity[0] {
			if b < 50000 || a.Samples[0][i] < 3 {
				continue
			}
			changed := true
			for _, old := range d.learned.Links {
				same := a.Name == old.Name || a.Profile != "" && a.Profile == old.Profile
				if same && now.Sub(old.Updated) < 18*time.Hour && math.Abs(old.Capacity[0][i]-b) < b*.15 {
					changed = false
				}
			}
			dirty = dirty || changed
		}
	}
	if !dirty {
		return
	}
	b, e := json.Marshal(data)
	if e == nil {
		e = atomicWrite(learnFile, b)
	}
	if e != nil {
		d.note("learning: " + e.Error())
		return
	}
	d.write = now
	d.learned = data
}
func (d *Controller) reset() {
	if d.cancel != nil {
		d.cancel()
		d.results = nil
	}
	d.learned = engine.LearnedBandwidth{}
	d.write = time.Time{}
	d.nextLearnCheck = time.Time{}
	for _, l := range d.topo.Links {
		l.Base = [2]float64{}
	}
	if d.sched != nil {
		d.sched.ResetLearning()
	}
	if e := os.Remove(learnFile); e != nil && !os.IsNotExist(e) {
		d.note(e.Error())
		return
	}
	d.note("learning reset")
}
func (d *Controller) updateTopology(t Topology) {
	old := d.topo
	changed := d.sched == nil || len(old.Links) != len(t.Links)
	// Jobs point at the stable Link object: a renewal on one family must not
	// cancel pending probes or erase the other family's health/RTT history.
	var previous [maxLinks + 1]*Link
	for _, l := range old.Links {
		previous[l.ID] = l
	}
	for i, l := range t.Links {
		prev := previous[l.ID]
		if prev == nil || prev.Policy != l.Policy {
			changed = true
			continue
		}
		if i >= len(old.Links) || old.Links[i] != prev || prev.Key != l.Key {
			changed = true
		}
		for f, p := range l.Paths {
			was := prev.Paths[f]
			if reflect.DeepEqual(p, was) {
				continue
			}
			// Prefix membership can change without the egress or probe source
			// changing. In that case only the IPv6 classification rules change.
			if p.Dev != was.Dev || p.Index != was.Index || p.GW != was.GW || p.IP != was.IP {
				if j := d.probes.pending[l.ID][f]; j != nil {
					j.cancel()
					d.probes.pending[l.ID][f] = nil
				}
				prev.Health[f] = Health{}
				if f == 0 {
					changed = true
					if d.results != nil {
						d.cancel()
						d.results = nil
					}
					prev.Base = [2]float64{}
				}
			}
			if p.Dev != was.Dev || p.Index != was.Index {
				// Aggregate byte counters may now span a different set of devices.
				prev.Rate = [2]float64{}
				prev.Sampled = time.Time{}
			}
			prev.Paths[f] = p
		}
		prev.Key = l.Key
		t.Links[i] = prev
	}
	d.topo = t
	if !changed {
		return
	}
	var ns []nics.Nic
	for _, l := range t.Links {
		ip := net.ParseIP(l.Paths[0].IP)
		if ip == nil {
			ip = net.IPv4zero
		}
		n := nics.Nic{Name: l.Key, Index: l.ID, IP: ip, Weight: 1}
		if l.Profile != "" {
			n.LearningProfile = fmt.Sprintf("%d/%s/%s", l.ID, l.Name, l.Profile)
		}
		ns = append(ns, n)
	}
	prev := d.learned
	// v0.1.4 persisted a combined v4+v6 path key even though these are v4
	// capacity samples. Keep all five v4 identity components for migration.
	prev.Links = append([]engine.LearnedLink(nil), prev.Links...)
	for i, e := range prev.Links {
		parts := strings.SplitN(e.Name, "/", 8)
		if len(parts) == 8 {
			prev.Links[i].Name = strings.Join(parts[:5], "/") + "///"
		}
	}
	if d.sched != nil {
		current := d.sched.ExportLearning()
		// Keep recent in-memory estimates when another WAN comes or goes.
		prev.Links = append(append([]engine.LearnedLink{}, prev.Links...), current.Links...)
		prev.Version = 1
	}
	d.sched = engine.NewScheduler(ns)
	d.sched.SetAuto(true)
	d.sched.ImportLearning(prev)
	d.samples = make([]engine.KernelSample, len(ns))
	d.scores = make([]engine.KernelScore, len(ns))
	d.note("interfaces updated")
}

// Hotplug is the fast path. Reconcile out-of-band edits/lost notifications
// periodically; poll faster while a configured uplink has no usable path.
func reconcileInterval(t Topology) time.Duration {
	for _, l := range t.Links {
		if l.Paths[0].Index == 0 && l.Paths[1].Index == 0 {
			return 6 * time.Second
		}
	}
	return 30 * time.Second
}

func (d *Controller) step(ctx context.Context) error {
	if err := d.reconcile(time.Now, topology, routes); err != nil {
		return err
	}
	t := d.topo
	lost, e := counters(t)
	if e != nil {
		return e
	}
	if lost {
		d.snapshot = snapshotGrace{} // counters confirmed a path vanished
		d.refresh = time.Time{}
		d.note("uplink disconnected; refreshing routes")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	source := d.counts.apply(t)
	if d.results != nil {
		select {
		case m, open := <-d.results:
			if !open {
				d.results = nil
				d.cancel()
				d.note("measurement finished")
			} else {
				for _, l := range t.Links {
					if l.Key == m.Key {
						if m.Err != nil {
							d.note(l.Name + ": " + m.Err.Error())
						} else {
							l.Base = m.Rate
						}
					}
				}
			}
		default:
		}
	}

	dt := time.Since(d.last)
	if dt > 30*time.Second || d.results != nil {
		dt = 0
	}
	d.last = time.Now()
	if e := d.rescore(source, dt); e != nil {
		return e
	}
	if d.results == nil {
		d.persist()
	}
	d.publishStatus(source, "")
	return nil
}

// Rescore with dt=0 on a live/dead transition: do not double-count the
// last interval's bytes in the bandwidth learner.
func (d *Controller) rescore(source string, dt time.Duration) error {
	t := d.topo
	for i, l := range t.Links {
		d.samples[i] = engine.KernelSample{Name: l.Key, Rate: l.Rate, Limit: l.Limit, Baseline: l.Base, RTT: l.Health[0].RTT, RTTAt: l.Health[0].Last, Jitter: l.Health[0].Jitter, Missed: l.Health[0].Missed, Priority: l.Priority, Live: l.Health[0].Live, Connections: l.Connections, NoCounts: source == ""}
		l.Base = [2]float64{}
	}
	d.sched.KernelScores(dt, d.samples, d.scores)
	for i, l := range t.Links {
		l.Score = d.scores[i]
	}
	return d.fw.sync(d.c, t)
}

// LuCI telemetry lives on tmpfs. An unwritable snapshot must neither stop
// nft watchdog refresh nor withdraw healthy links. Keep attempts bounded.
func (d *Controller) publishStatus(source, problem string) {
	now := time.Now()
	if now.Before(d.nextStatusTry) {
		return
	}
	if err := d.status(source, problem); err != nil {
		if d.nextStatusTry.IsZero() {
			msg := "status snapshot: " + err.Error()
			d.note(msg)
			fmt.Fprintln(os.Stderr, msg)
		}
		d.nextStatusTry = now.Add(10 * time.Second)
	} else {
		d.nextStatusTry = time.Time{}
	}
}
func (d *Controller) status(source, problem string) error {
	type row struct {
		Name, Device     string
		Live, Live6      bool
		RTT, Load        float64
		Rate, Capacity   [2]float64
		Bytes            [2]uint64
		Connections, UDP int64
		Share, GameShare int
		Probe            [2]probeStatus
		IPv4Policy       string
		Capped           bool
	}
	rows := []row{}
	for _, l := range d.topo.Links {
		rows = append(rows, row{l.Name, l.Paths[0].Dev, l.Health[0].Live, l.Health[1].Live, float64(l.Health[0].RTT) / 1e6, l.Score.Load, l.Rate, l.Score.Capacity, l.Total, l.Connections, l.UDP, l.Share, l.GameShare, [2]probeStatus{probeSnapshot(l, 0, true), probeSnapshot(l, 1, d.c.IPv6)}, selectionReason(d.c, d.topo, l), l.Limit[0] > 0 || l.Limit[1] > 0})
	}
	var cpu float64
	if data, e := os.ReadFile("/proc/stat"); e == nil {
		line, _, _ := strings.Cut(string(data), "\n")
		values := strings.Fields(line)
		var total, idle uint64
		for i, s := range values[1:min(len(values), 9)] {
			n, _ := strconv.ParseUint(s, 10, 64)
			total += n
			if i == 3 || i == 4 {
				idle += n
			}
		}
		if total > d.cpu && d.cpu != 0 {
			cpu = 100 * (1 - float64(idle-d.idle)/float64(total-d.cpu))
		}
		d.cpu = total
		d.idle = idle
	}
	var rss uint64
	if b, e := os.ReadFile("/proc/self/statm"); e == nil {
		if fields := strings.Fields(string(b)); len(fields) > 1 {
			rss, _ = strconv.ParseUint(fields[1], 10, 64)
			rss *= uint64(os.Getpagesize())
		}
	}
	n := measurementCount(d.topo)
	b, e := json.Marshal(map[string]any{
		"measure_count": n, "measure_ready": d.c.Server != "" && n > 0,
		"measure_cooldown": max(0, int(math.Ceil(d.measureCooldown().Seconds()))),
		"game":             d.c.Game,
		"running":          true, "time": time.Now().Unix(), "links": rows, "cpu": cpu, "rss": rss,
		"error": problem, "measuring": d.results != nil, "log": d.log,
		"counts": source != "", "count_source": source, "manual": d.c.Manual,
		"connlimit": d.fw.connlimit, "kernel_timeout": !d.fw.timeout,
	})
	if e != nil {
		return e
	}
	write := d.statusWriter
	if write == nil {
		write = atomicWrite
	}
	return write(runDir+"/status.json", b)
}
func (d *Controller) measureCooldown() time.Duration {
	return 5*time.Minute - time.Since(d.measured)
}

func (d *Controller) startMeasure(ctx context.Context) {
	if d.c.Server == "" {
		d.note("set a reference server first")
		return
	}
	if measurementCount(d.topo) == 0 {
		d.note("no eligible IPv4 uplink for measurement")
		return
	}
	if d.results != nil || d.measureCooldown() > 0 {
		d.note("measurement cooldown")
		return
	}
	d.measured = time.Now()
	ch := make(chan measurement, maxLinks)
	sub, cancel := context.WithCancel(ctx)
	d.cancel = cancel
	d.results = ch
	d.note("measurement started")
	// The loop can invalidate paths as devices unplug; do not share mutable
	// Link records with the measurement goroutine.
	var selection Topology
	for _, l := range d.topo.Links {
		if measureEligible(l) {
			selection.Links = append(selection.Links, &Link{Policy: l.Policy, Key: l.Key, Paths: l.Paths})
		}
	}
	go measureAll(sub, selection, d.c.Server, ch)
}

func (d *Controller) cleanup() error {
	d.snapshot = snapshotGrace{}
	d.probes.stop()
	if d.results != nil {
		d.cancel()
		d.results = nil
	}
	for _, l := range d.topo.Links {
		l.Health = [2]Health{}
	}
	os.Remove(runDir + "/status.json")
	fwErr := d.fw.remove()
	if fwErr == nil {
		// No selectors survived a successful cleanup. A read-only grace
		// period never enters here, so it keeps reporting the applied shares.
		for _, l := range d.topo.Links {
			l.Share, l.GameShare = 0, 0
		}
	}
	return errors.Join(fwErr, routes(d.c, Topology{}, true))
}
func run() error {
	if e := os.MkdirAll(runDir, 0700); e != nil {
		return e
	}
	lock, e := os.OpenFile(runDir+"/lock", os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	defer lock.Close()
	cleanup := len(os.Args) == 2 && os.Args[1] == "cleanup"
	for n := 0; ; n++ {
		e = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if e == nil {
			break
		}
		if !cleanup || e != unix.EWOULDBLOCK || n >= 40 {
			return e
		}
		time.Sleep(100 * time.Millisecond)
	}
	d := Controller{}
	if e = d.cleanup(); e != nil {
		return e
	}
	if cleanup {
		return nil
	}
	d.c, e = config()
	if e != nil || !d.c.Enabled {
		return e
	}
	defer d.cleanup()
	d.learned = loadLearning()
	if st, e := os.Stat(learnFile); e == nil && time.Since(st.ModTime()) >= 0 {
		d.write = st.ModTime()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, syscall.SIGHUP, syscall.SIGUSR1, syscall.SIGUSR2)
	defer signal.Stop(ch)
	go d.counts.watch()
	defer func() { d.probes.stop(); d.probes.workers.Wait() }()
	delay := 2 * time.Second
	var next time.Time // first pass is immediate
	timer := time.NewTimer(0)
	defer timer.Stop()
	backoff := func(err error) {
		d.note(err.Error())
		d.cleanup()
		d.publishStatus("", err.Error())
		d.refresh = time.Time{}
		delay = min(30*time.Second, 2*delay)
		next = time.Now().Add(delay)
	}
	for ctx.Err() == nil {
		if !time.Now().Before(next) {
			if err := d.step(ctx); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				backoff(err)
			} else {
				delay = 2 * time.Second
				next = time.Now().Add(delay)
			}
		}
		// Keep an absolute deadline: a stream of probe completions must not
		// postpone counters, reconciliation, status or the alive-set heartbeat.
		// Probe deadlines run independently of counter samples. During error
		// backoff only step may re-establish ownership of routes/firewall.
		wake := next
		if delay == 2*time.Second && d.sched != nil {
			if due := d.probes.schedule(ctx, d.c, d.topo, probeTCP); !due.IsZero() && due.Before(wake) {
				wake = due
			}
		}
		timer.Reset(time.Until(wake))
		select {
		case <-ctx.Done():
			return nil
		case r := <-d.probes.done:
			if d.probes.apply(r, d.c) {
				source := d.counts.apply(d.topo)
				err := d.rescore(source, 0)
				if err == nil {
					d.publishStatus(source, "")
				}
				if err != nil {
					backoff(err)
				}
			}
		case s := <-ch:
			switch s {
			case syscall.SIGUSR1:
				d.startMeasure(ctx)
			case syscall.SIGUSR2:
				d.reset()
			case syscall.SIGHUP:
				d.refresh = time.Time{}
				// Coalesce netifd event bursts. A stable path gets an immediate
				// scan; events just after a scan schedule a trailing rescan.
				deadline := d.scanned.Add(500 * time.Millisecond)
				if delay == 2*time.Second && next.After(deadline) {
					next = deadline
				}
			}
		case <-timer.C:
		}
	}
	return nil
}
func main() {
	runtime.GOMAXPROCS(min(2, runtime.NumCPU()))
	debug.SetMemoryLimit(20 << 20)
	var e error
	if len(os.Args) > 1 && strings.HasPrefix(os.Args[1], "update-") {
		if len(os.Args) != 2 {
			e = errors.New("unexpected arguments to updater")
		} else {
			e = updater.Command(os.Args[1])
		}
	} else {
		e = run()
	}
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
