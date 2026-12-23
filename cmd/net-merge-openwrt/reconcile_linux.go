package main

import (
	"errors"
	"reflect"
	"slices"
	"time"
)

// A read error never represents an ownership conflict or a partial write.
// Only use it when the reader has not already observed state requiring repair.
type snapshotReadError struct{ error }

func (e snapshotReadError) Unwrap() error { return e.error }

type snapshotGrace struct {
	verified bool
	until    time.Time
	failures int
}

const snapshotRetry = 2 * time.Second
const snapshotGraceLimit = 8 * time.Second

// Ignore runtime counters/health; even during grace, a successfully observed
// change in assigned paths (including loss), LANs or local prefixes wins.
func sameSnapshot(a, b Topology, full bool) bool {
	if len(a.Links) != len(b.Links) || !slices.Equal(a.LAN, b.LAN) {
		return false
	}
	for i, l := range a.Links {
		other := b.Links[i]
		if l.Policy != other.Policy || !reflect.DeepEqual(l.Paths, other.Paths) {
			return false
		}
	}
	return !full || a.Default == b.Default && slices.Equal(a.Local[0], b.Local[0]) && slices.Equal(a.Local[1], b.Local[1])
}

// A read-only failure may preserve a last-known-good policy only if none of
// the observations made before the failure contradict that policy. No grace at first startup or
// after cleanup. The first attempt's start time (not each failure) bounds
// retention, including time spent waiting for ubus. Repeated hotplug signals
// cannot restart the grace period. The independent nft watchdog remains active.
func (d *Controller) reconcile(clock func() time.Time, read func(Config) (Topology, error), apply func(Config, Topology, bool) error) error {
	start := clock()
	if start.Before(d.refresh) && (d.snapshot.until.IsZero() || start.Before(d.snapshot.until)) {
		return nil
	}
	d.scanned = start
	t, err := read(d.c)
	complete := err == nil
	if complete {
		err = apply(d.c, t, false)
	}
	if err == nil {
		d.updateTopology(t)
		d.snapshot = snapshotGrace{verified: true}
		d.refresh = clock().Add(reconcileInterval(t))
		return nil
	}
	var ro snapshotReadError
	// A nil Links slice on a read error means no netifd snapshot was available.
	// A partial snapshot still contains the LAN/WAN paths we could verify.
	if d.snapshot.verified && errors.As(err, &ro) && (!complete && t.Links == nil || sameSnapshot(d.topo, t, complete)) {
		if d.snapshot.until.IsZero() {
			d.snapshot.until = start.Add(snapshotGraceLimit)
		}
		end := clock()
		if d.snapshot.failures < 2 && end.Before(d.snapshot.until) {
			d.snapshot.failures++
			d.refresh = end.Add(snapshotRetry)
			if d.refresh.After(d.snapshot.until) {
				d.refresh = d.snapshot.until
			}
			d.note("retrying topology read; keeping last verified policy: " + err.Error())
			return nil
		}
	}
	d.snapshot = snapshotGrace{}
	return err // normal fail-open/backoff
}
