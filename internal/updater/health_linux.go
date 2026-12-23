// Observe only. Never start a stopped service or undo a successful package
// transaction in response to an unavailable WAN or rpcd reload.
package updater

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"time"
)

type serviceMonitor struct {
	pid            func(context.Context) (int, error)
	ready          func(context.Context, int, time.Time) bool
	wait, timeStep time.Duration
}

func newServiceMonitor() serviceMonitor {
	return serviceMonitor{controllerPID, currentStatus, 24 * time.Second, time.Second}
}

func ubusJSON(ctx context.Context, object, method, arg string, dst any) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ubus", "call", object, method, arg)
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	out := &apkOutput{max: 128 << 10}
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		return err
	}
	if out.truncated {
		return errors.New("ubus output too large")
	}
	return json.Unmarshal(out.buf.Bytes(), dst)
}

type serviceEntry struct {
	Instances map[string]struct {
		Running *bool
		PID     int
	}
}

func observedPID(services map[string]serviceEntry) (int, error) {
	if services == nil {
		return -1, errors.New("no procd response")
	}
	row, ok := services["net-merge"].Instances["controller"]
	if !ok {
		return 0, nil
	}
	if row.Running == nil {
		return -1, errors.New("unknown procd state")
	}
	if !*row.Running {
		return 0, nil
	}
	if row.PID <= 0 {
		return -1, errors.New("missing controller PID")
	}
	return row.PID, nil
}
func controllerPID(ctx context.Context) (int, error) {
	var services map[string]serviceEntry
	if err := ubusJSON(ctx, "service", "list", `{"name":"net-merge"}`, &services); err != nil {
		return -1, err
	}
	return observedPID(services)
}

func currentStatus(ctx context.Context, pid int, since time.Time) bool {
	if pid <= 0 {
		return false
	}
	live, e := os.Stat("/proc/" + strconv.Itoa(pid) + "/exe")
	installed, f := os.Stat("/usr/sbin/net-merge")
	if e != nil || f != nil || !os.SameFile(live, installed) {
		return false
	}
	var status struct {
		Running bool
		Time    int64
		Error   string
	}
	if ubusJSON(ctx, "net-merge", "status", "{}", &status) != nil {
		return false
	}
	// rpcd serves a cached file for up to 45 s. Demand a heartbeat from
	// after the transaction, not a cached response from the previous version.
	return status.Running && status.Error == "" && status.Time > since.Unix() && status.Time <= time.Now().Unix()
}
func (m serviceMonitor) before() int {
	if m.pid == nil {
		return -1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	pid, e := m.pid(ctx)
	if e != nil {
		return -1
	}
	return pid
}
func (m serviceMonitor) after(before int) string {
	if before < 0 {
		return "unknown"
	}
	if before == 0 {
		return "not_running_before"
	}
	since := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), m.wait)
	defer cancel()
	tick := time.NewTicker(m.timeStep)
	defer tick.Stop()
	for {
		if pid, e := m.pid(ctx); e == nil && pid > 0 && m.ready(ctx, pid, since) {
			return "verified"
		}
		select {
		case <-ctx.Done():
			return "unconfirmed"
		case <-tick.C:
		}
	}
}
