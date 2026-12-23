package updater

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	runDir   = "/var/run/net-merge-update"
	interval = 12 * time.Hour
	retry    = 15 * time.Minute
)

type state struct {
	Phase     string `json:"phase"`
	Installed string `json:"installed,omitempty"`
	Latest    string `json:"latest,omitempty"`
	Checked   int64  `json:"checked,omitempty"`
	Attempt   int64  `json:"attempt,omitempty"`
	Ticket    string `json:"ticket,omitempty"`
	Runtime   string `json:"runtime,omitempty"` // last install verification, not live status
	Error     string `json:"error,omitempty"`
}

type worker struct {
	dir    string
	now    func() time.Time
	local  func() (string, error)
	remote func() (candidate, error)
	apply  func(candidate) error
	health serviceMonitor
}

func (w worker) lock() (*os.File, error) {
	if e := os.Mkdir(w.dir, 0700); e != nil && !os.IsExist(e) {
		return nil, e
	}
	info, e := os.Lstat(w.dir)
	if e != nil {
		return nil, e
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm() != 0700 || int(st.Uid) != os.Geteuid() {
		return nil, errors.New("unsafe update state directory")
	}
	f, e := os.OpenFile(w.dir+"/lock", os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); e != nil {
		f.Close()
		return nil, e
	}
	return f, nil
}
func (w worker) load() state {
	var s state
	if b, e := os.ReadFile(w.dir + "/status.json"); e == nil && len(b) <= 4096 && json.Unmarshal(b, &s) == nil {
		return s
	}
	return state{Phase: "unknown"}
}
func (w worker) save(s state) error {
	b, e := json.Marshal(s)
	if e != nil {
		return e
	}
	if e = os.WriteFile(w.dir+"/status.new", b, 0600); e != nil {
		return e
	}
	return os.Rename(w.dir+"/status.new", w.dir+"/status.json")
}

// The timer sleeps between checks. Brief wakeups detect interrupted workers,
// changes to the clock, retries after boot without WAN and manually refreshed deadlines.
func (w worker) due(s state) time.Duration {
	if s.Phase == "checking" || s.Phase == "installing" {
		return 0
	} // holding the lock proves the old worker is gone
	delay := interval
	if s.Phase == "error" {
		delay = retry
	}
	age := w.now().Sub(time.Unix(s.Attempt, 0))
	if s.Attempt <= 0 || age < 0 || age >= delay {
		return 0
	}
	return delay - age
}

func (w worker) fail(s state, e error) error {
	s.Phase, s.Ticket = "error", ""
	s.Error = e.Error()
	if len(s.Error) > 512 {
		s.Error = s.Error[:512]
	}
	return w.save(s)
}

func (w worker) process(s state, installing bool) error {
	installed, e := w.local()
	if e != nil {
		return w.fail(s, e)
	}
	if s.Installed != installed {
		s.Runtime = ""
	}
	s.Installed = installed
	c, e := w.remote()
	if e != nil {
		return w.fail(s, e)
	}
	s.Checked = w.now().Unix()
	s.Latest = c.Version
	n, e := compare(c.Version, installed)
	if e != nil {
		return w.fail(s, e)
	}
	if installing {
		if n <= 0 || s.Ticket == "" || s.Ticket != c.ticket() {
			return w.fail(s, errors.New("release changed; check again before installing"))
		}
		before := w.health.before()
		s.Runtime = ""
		if e = w.apply(c); e != nil {
			return w.fail(s, e)
		}
		s.Phase, s.Installed, s.Ticket = "installed", c.Version, ""
		s.Runtime = w.health.after(before)
	} else if n > 0 {
		s.Phase, s.Ticket = "ready", c.ticket()
	} else {
		s.Phase, s.Ticket = "current", ""
	}
	s.Error = ""
	return w.save(s)
}

func (w worker) launch(installing bool, in io.Reader) (string, error) {
	lock, e := w.lock()
	if errors.Is(e, unix.EWOULDBLOCK) {
		return "busy", nil
	}
	if e != nil {
		return "launch", e
	}
	// On success, fd 3 in the new session keeps the SAME open-file-description
	// lock alive after rpcd exits, even when apk reloads rpcd and init scripts.
	defer lock.Close()
	s := w.load()
	if installing {
		var request struct{ Ticket string }
		b, e := io.ReadAll(io.LimitReader(in, 2049))
		age := w.now().Sub(time.Unix(s.Checked, 0))
		if e != nil || len(b) > 2048 || json.Unmarshal(b, &request) != nil || s.Phase != "ready" ||
			age < 0 || age >= interval || s.Ticket == "" || request.Ticket != s.Ticket {
			return "stale", nil
		}
		s.Phase = "installing"
	} else {
		s.Phase, s.Ticket = "checking", ""
	}
	s.Attempt, s.Error = w.now().Unix(), ""
	if e = w.save(s); e != nil {
		return "launch", e
	}
	cmd := exec.Command("/proc/self/exe", "update-worker")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{lock}
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	if e = cmd.Start(); e != nil {
		return "launch", w.fail(s, e)
	}
	return "", cmd.Process.Release()
}

func (w worker) periodic() time.Duration {
	lock, e := w.lock()
	if e != nil {
		return time.Minute
	}
	defer lock.Close()
	s := w.load()
	if d := w.due(s); d > 0 {
		return min(d, retry)
	}
	if s.Phase == "installing" { // never repeat an interrupted transaction
		s.Attempt = w.now().Unix()
		_ = w.fail(s, errors.New("previous install was interrupted; verify the installed packages"))
		return retry
	}
	s.Phase, s.Error, s.Ticket, s.Attempt = "checking", "", "", w.now().Unix()
	if w.save(s) != nil || w.process(s, false) != nil {
		return retry
	}
	return min(retry, w.due(w.load()))
}

// Command is called before entering the controller, so update checks never
// change WAN rules or consult the load-balancing enable/autostart settings.
func Command(mode string) error {
	w := worker{runDir, time.Now, installedVersion, latest, install, newServiceMonitor()}
	switch mode {
	case "update-check", "update-install":
		reason, e := w.launch(mode == "update-install", os.Stdin)
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
		}
		if reason != "" {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": false, "error": reason})
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": true})
	case "update-periodic":
		// Bound polling overhead; no network access unless the cached deadline is due.
		seconds := max(int64(1), int64(w.periodic()/time.Second))
		fmt.Println(seconds)
		return nil
	case "update-active-status":
		// Normally status is a plain tmpfs read. If an active worker died and
		// the timer was disabled, do not leave the UI permanently busy.
		lock, e := w.lock()
		s := w.load()
		if e == nil {
			defer lock.Close()
			if s.Phase == "checking" || s.Phase == "installing" {
				s.Attempt = w.now().Unix()
				if err := w.fail(s, errors.New("operation was interrupted; check the installed packages and refresh")); err != nil {
					return err
				}
				s = w.load()
			}
		} else if !errors.Is(e, unix.EWOULDBLOCK) {
			return e
		}
		return json.NewEncoder(os.Stdout).Encode(s)
	case "update-worker":
		lock := os.NewFile(3, "update lock")
		if lock == nil {
			return errors.New("missing update lock")
		}
		defer lock.Close()
		// Only this worker owns the inherited lock; package scripts must not
		// pass it to unrelated background services.
		unix.CloseOnExec(int(lock.Fd()))
		a, e := lock.Stat()
		if e != nil {
			return e
		}
		b, e := os.Stat(w.dir + "/lock")
		if e != nil {
			return e
		}
		if !os.SameFile(a, b) || unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
			return errors.New("invalid update lock")
		}
		s := w.load()
		if s.Phase != "checking" && s.Phase != "installing" {
			return errors.New("no pending update job")
		}
		return w.process(s, s.Phase == "installing")
	default:
		return fmt.Errorf("unknown updater command: %s", strings.TrimPrefix(mode, "update-"))
	}
}
