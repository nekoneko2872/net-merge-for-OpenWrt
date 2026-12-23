package updater

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestProcdController(t *testing.T) {
	for _, tc := range []struct {
		b   string
		pid int
	}{
		{`{}`, 0}, {`{"net-merge":{"instances":{}}}`, 0},
		{`{"net-merge":{"instances":{"controller":{"running":false}}}}`, 0},
		{`{"net-merge":{"instances":{"controller":{"running":true,"pid":7}}}}`, 7},
		{`{"net-merge":{"instances":{"controller":{}}}}`, -1}, {`null`, -1},
		{`{"net-merge":{"instances":{"controller":{"running":true}}}}`, -1},
	} {
		var s map[string]serviceEntry
		if e := json.Unmarshal([]byte(tc.b), &s); e != nil {
			t.Fatal(e)
		}
		pid, e := observedPID(s)
		if pid != tc.pid || (e != nil) != (tc.pid < 0) {
			t.Fatal(tc, pid, e)
		}
	}
}
func TestHealthChecksOnlyRunningServices(t *testing.T) {
	queries, reads := 0, 0
	m := serviceMonitor{pid: func(context.Context) (int, error) { queries++; return 77, nil },
		ready: func(context.Context, int, time.Time) bool { reads++; return reads == 2 }, wait: time.Second, timeStep: time.Millisecond}
	if m.after(-1) != "unknown" || m.after(0) != "not_running_before" || queries != 0 || reads != 0 {
		t.Fatal("unnecessary probes")
	}
	if m.after(m.before()) != "verified" || reads != 2 {
		t.Fatal("did not wait for heartbeat")
	}
	m.pid = func(context.Context) (int, error) { return -1, errors.New("rpcd offline") }
	m.wait = 3 * time.Millisecond
	if m.before() != -1 || m.after(22) != "unconfirmed" {
		t.Fatal("rpcd failure")
	}
}
