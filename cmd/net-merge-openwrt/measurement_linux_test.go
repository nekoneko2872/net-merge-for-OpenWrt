package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAdaptiveMeasurementAsymmetric(t *testing.T) {
	for _, rates := range [][2]float64{{50e6 / 8, 2e6 / 8}, {2e6 / 8, 50e6 / 8}} {
		var totals, calls [2]int
		var ends [2]time.Time
		m := measureLink(t.Context(), "A", func(ctx context.Context, up bool, n int, pilot bool) (int, time.Duration, error) {
			d := 0
			if up {
				d = 1
			}
			end, ok := ctx.Deadline()
			if !ok || time.Until(end) > referenceTimeout || (!pilot && !end.Equal(ends[d])) {
				t.Fatal("not a shared directional deadline")
			}
			ends[d] = end
			if pilot != (calls[d] == 0) || pilot && n != pilotSize {
				t.Fatal("unexpected pilot", calls, n)
			}
			calls[d]++
			totals[d] += n
			dur := time.Duration(float64(n) / rates[d] * float64(time.Second))
			if dur > referenceTimeout {
				return 0, dur, context.DeadlineExceeded
			}
			return n, dur, nil
		})
		for d, rate := range rates {
			if calls[d] != 2 || totals[d] > referenceSize || m.Err[d] != nil || math.Abs(m.Rate[d]/rate-1) > 1e-5 {
				t.Fatal(calls, totals, m)
			}
			if rate == 2e6/8 && (totals[d] <= pilotSize || totals[d] > 1<<20) {
				t.Fatal("slow link was sent inappropriate payload", totals[d])
			}
		}
	}
}

func TestIndependentReferenceFailuresPreserveBaseline(t *testing.T) {
	for bad := 0; bad < 2; bad++ {
		errFail := errors.New("reference unavailable")
		m := measureLink(t.Context(), "wan", func(_ context.Context, up bool, n int, pilot bool) (int, time.Duration, error) {
			d := 0
			if up {
				d = 1
			}
			if d == bad && !pilot {
				return n / 2, time.Second, errFail
			}
			return n, time.Second, nil
		})
		l := &Link{Key: "wan", Policy: Policy{Measure: true}, Paths: [2]Path{{Index: 1}, {}}, Base: [2]float64{1, 2}}
		d := Controller{topo: Topology{Links: []*Link{l}}}
		d.applyMeasurement(m)
		if !errors.Is(m.Err[bad], errFail) || m.Rate[bad] != 0 || l.Base[bad] != float64(bad+1) || l.Base[1-bad] <= 2 || len(d.log) != 1 {
			t.Fatal(bad, m, l.Base, d.log)
		}
	}
}

func TestReferenceStageWireAndLegacyPeer(t *testing.T) {
	size := pilotSize + 435 // force a final, partial buffer
	for _, kind := range []string{"download", "upload", "short", "encoded", "wrongLength", "legacy"} {
		t.Run(kind, func(t *testing.T) {
			handled := make(chan struct{}, 2)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handled <- struct{}{}
				if kind == "upload" {
					body, err := io.ReadAll(r.Body)
					if err != nil || r.URL.Path != "/__up" || r.Method != "POST" || !bytes.Equal(body, make([]byte, size)) {
						t.Errorf("invalid upload, %d bytes", len(body))
					}
					w.WriteHeader(http.StatusNoContent)
					return
				}
				want := size
				if kind == "legacy" {
					want = pilotSize
				}
				if r.URL.Path != "/__down" || r.URL.Query().Get("bytes") != strconv.Itoa(want) {
					t.Errorf("unexpected path %s", r.URL)
				}
				if kind == "wrongLength" {
					want--
				}
				if kind == "legacy" {
					want = referenceSize
				}
				w.Header().Set("Content-Length", strconv.Itoa(want))
				if kind == "encoded" {
					w.Header().Set("Content-Encoding", "gzip")
				}
				if kind == "short" {
					want /= 2
				}
				_, _ = io.CopyN(w, measureZeros{}, int64(want))
			}))
			defer srv.Close()
			host := strings.TrimPrefix(srv.URL, "http://")
			transfer := func(ctx context.Context, up bool, n int, pilot bool) (int, time.Duration, error) {
				return referenceStage(ctx, func(ctx context.Context, _ Path, _ uint32, host string) (net.Conn, error) {
					return new(net.Dialer).DialContext(ctx, "tcp", host)
				}, Path{}, 0, host, up, n, pilot, bytes.Repeat([]byte{0xAB}, 1024))
			}
			if kind == "legacy" {
				r, err := measureDirection(t.Context(), false, transfer)
				if err != nil || r <= 0 || len(handled) != 1 {
					t.Fatal(r, err, len(handled))
				}
				return
			}
			n, _, e := transfer(t.Context(), kind == "upload", size, true)
			if kind == "download" || kind == "upload" {
				if e != nil || n != size {
					t.Fatal(n, e)
				}
			} else if e == nil || n != 0 {
				t.Fatal("accepted invalid transfer", n, e)
			}
		})
	}
}

type measureZeros struct{}

func (measureZeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }

func TestReferenceCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	m := measureLink(ctx, "wan", func(_ context.Context, _ bool, n int, _ bool) (int, time.Duration, error) {
		calls++
		cancel()
		return n, time.Second, nil
	})
	if calls != 1 || m.Err[0] == nil || m.Err[1] == nil || m.Rate != ([2]float64{}) {
		t.Fatal(calls, m)
	}
}

func TestManualMeasurementReferencePeer(t *testing.T) {
	// Optional real dial/socket marks to the project's private loopback lab
	// peer; normal unit tests do not need network configuration or privileges.
	port := os.Getenv("NM_TEST_LOCAL_REFERENCE_PORT")
	if port == "" {
		t.Skip("no loopback lab peer configured")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		t.Fatal("invalid loopback lab port")
	}
	link := &Link{Policy: Policy{ID: 1, Measure: true}, Key: "lo", Paths: [2]Path{{Index: 1, Dev: "lo", IP: "127.0.0.1"}, {}}}
	d := &Controller{c: Config{Server: fmt.Sprintf("127.0.0.1:%d", n)}, topo: Topology{Links: []*Link{link}}}
	d.startMeasure(t.Context())
	if d.results == nil {
		t.Fatal(d.log)
	}
	defer d.cancel()
	select {
	case m := <-d.results:
		d.applyMeasurement(m)
		t.Logf("HTTP baseline: down %.2f / up %.2f Mbit/s", link.Base[0]*8/1e6, link.Base[1]*8/1e6)
		if m.Err[0] != nil || m.Err[1] != nil || link.Base[0] <= 0 || link.Base[1] <= 0 {
			t.Fatal(m)
		}
	case <-time.After(2*referenceTimeout + time.Second):
		t.Fatal("measurement hung")
	}
}
