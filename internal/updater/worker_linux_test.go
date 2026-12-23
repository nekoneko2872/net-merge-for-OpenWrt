package updater

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestScheduleAndApprovals(t *testing.T) {
	now := time.Unix(1700000000, 0)
	local := "0.1.2-r1"
	c, err := parsed(stableRelease())
	if err != nil {
		t.Fatal(err)
	}
	remoteReads, installs := 0, 0
	var remoteError error
	w := worker{filepath.Join(t.TempDir(), "run"), func() time.Time { return now }, func() (string, error) { return local, nil }, func() (candidate, error) { remoteReads++; return c, remoteError }, func(c candidate) error { installs++; local = c.Version; return nil }, serviceMonitor{}}
	if w.periodic() <= 0 || w.load().Phase != "ready" || w.load().Installed != local || installs != 0 || remoteReads != 1 {
		t.Fatal(w.load(), installs, remoteReads)
	}
	// UI reads and timer restarts can re-read local state but never poll
	// GitHub before due, and periodic checks never install a package.
	now = now.Add(interval - time.Second)
	if w.periodic() != time.Second || remoteReads != 1 || installs != 0 {
		t.Fatal("early check")
	}
	s := w.load()
	for _, input := range []string{"{}", `{"ticket":"bad"}`, strings.Repeat(" ", 2049)} {
		if reason, e := w.launch(true, strings.NewReader(input)); e != nil || reason != "stale" {
			t.Fatal(reason, e)
		}
	}
	approval := `{"ticket":"` + s.Ticket + `"}`
	now = now.Add(time.Second)
	if reason, e := w.launch(true, strings.NewReader(approval)); e != nil || reason != "stale" {
		t.Fatal("expired", reason, e)
	}
	if w.periodic() <= 0 || remoteReads != 2 || installs != 0 {
		t.Fatal("12h check")
	}
	s = w.load()
	// The same version can be re-published with different asset bytes.
	c.Sizes[keyName]++
	if e := w.process(s, true); e != nil || w.load().Phase != "error" || installs != 0 || w.load().Ticket != "" {
		t.Fatal(w.load(), e, installs)
	}
	if w.due(w.load()) != retry {
		t.Fatal("failed check backoff")
	}
	now = now.Add(retry)
	w.periodic()
	if w.load().Phase != "ready" {
		t.Fatal(w.load())
	}
	if e := w.process(w.load(), true); e != nil || w.load().Phase != "installed" || installs != 1 || w.load().Ticket != "" || w.load().Installed != c.Version {
		t.Fatal(w.load(), e, installs)
	}
	now = now.Add(interval)
	w.periodic()
	if w.load().Phase != "current" || installs != 1 {
		t.Fatal(w.load())
	}
	now = now.Add(interval)
	remoteError = errors.New("network unavailable")
	w.periodic()
	if w.load().Phase != "error" || w.due(w.load()) != retry || installs != 1 {
		t.Fatal(w.load())
	}
	// A dead installer is not restarted, even when the timer wakes.
	if e := w.save(state{Phase: "installing"}); e != nil {
		t.Fatal(e)
	}
	w.periodic()
	if w.load().Phase != "error" || !strings.Contains(w.load().Error, "interrupted") || installs != 1 {
		t.Fatal(w.load())
	}
}
func TestLocksAndPrivateDirectory(t *testing.T) {
	w := worker{dir: filepath.Join(t.TempDir(), "run")}
	f, e := w.lock()
	if e != nil {
		t.Fatal(e)
	}
	if _, e := w.lock(); !errors.Is(e, unix.EWOULDBLOCK) {
		t.Fatal("overlapping workers", e)
	}
	if reason, e := w.launch(true, strings.NewReader("{}")); reason != "busy" || e != nil {
		t.Fatal(reason, e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
	if f, e = w.lock(); e != nil {
		t.Fatal(e)
	}
	f.Close()
	if e = os.Chmod(w.dir, 0777); e != nil {
		t.Fatal(e)
	}
	if f, e = w.lock(); e == nil {
		f.Close()
		t.Fatal("accepted public state dir")
	}
	w.dir = filepath.Join(t.TempDir(), "link")
	if e = os.Symlink(t.TempDir(), w.dir); e != nil {
		t.Fatal(e)
	}
	if f, e = w.lock(); e == nil {
		f.Close()
		t.Fatal("accepted symlink")
	}
}
