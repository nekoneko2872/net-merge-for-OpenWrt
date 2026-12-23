package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// Only the numeric administrator-configured endpoint is contacted. Bound the
// whole direction (including both connections) in time and requested bytes.
const (
	referenceSize    = 8 << 20
	pilotSize        = 32 << 10
	referenceTimeout = 15 * time.Second
	referenceWindow  = 3 * time.Second
)

type measurement struct {
	Key  string
	Rate [2]float64
	Err  [2]error
}
type referenceDial func(context.Context, Path, uint32, string) (net.Conn, error)
type referenceTransfer func(context.Context, bool, int, bool) (int, time.Duration, error)

// A successful stage represents a whole download, or an upload acknowledged
// after its whole body was sent. Never learn from a timeout or short transfer.
func referenceStage(ctx context.Context, open referenceDial, p Path, mark uint32, server string, up bool, size int, pilot bool, buf []byte) (int, time.Duration, error) {
	conn, err := open(ctx, p, mark, server)
	if err != nil {
		return 0, 0, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if end, ok := ctx.Deadline(); ok {
		if err = conn.SetDeadline(end); err != nil {
			return 0, 0, err
		}
	}
	method, path, send := "GET", "/__down?bytes="+strconv.Itoa(size), 0
	if up {
		method, path, send = "POST", "/__up", size
		clear(buf)
	}
	start := time.Now()
	if _, err = fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\nContent-Length: %d\r\n\r\n", method, path, server, send); err != nil {
		return 0, 0, err
	}
	for left := send; left > 0; {
		part := buf[:min(left, len(buf))]
		n, err := conn.Write(part)
		if err != nil {
			return 0, 0, err
		}
		if n != len(part) {
			return 0, 0, io.ErrShortWrite
		}
		left -= n
	}
	reader := bufio.NewReader(conn)
	first, err := reader.ReadSlice('\n')
	if err != nil {
		return 0, 0, fmt.Errorf("reference response: %w", err)
	}
	status := strings.Fields(string(first))
	if len(status) < 2 || (status[0] != "HTTP/1.0" && status[0] != "HTTP/1.1") {
		return 0, 0, errors.New("invalid reference HTTP response")
	}
	code, err := strconv.Atoi(status[1])
	if err != nil || len(status[1]) != 3 || code < 200 || code >= 300 || !up && code != 200 {
		return 0, 0, errors.New("unsuccessful reference HTTP response")
	}
	length, total := -1, 0
	for i := 0; ; i++ {
		line, err := reader.ReadSlice('\n')
		if err != nil {
			return 0, 0, fmt.Errorf("reference headers: %w", err)
		}
		total += len(line)
		if i > 64 || total > 16384 {
			return 0, 0, errors.New("reference headers too large")
		}
		if string(line) == "\r\n" {
			break
		}
		if up {
			continue
		}
		k, v, ok := strings.Cut(string(line), ":")
		if !ok {
			return 0, 0, errors.New("invalid reference header")
		}
		if strings.EqualFold(k, "Transfer-Encoding") || strings.EqualFold(k, "Content-Encoding") && !strings.EqualFold(strings.TrimSpace(v), "identity") {
			return 0, 0, errors.New("encoded reference downloads not supported")
		}
		if strings.EqualFold(k, "Content-Length") {
			if length != -1 {
				return 0, 0, errors.New("duplicate reference length")
			}
			length, err = strconv.Atoi(strings.TrimSpace(v))
			if err != nil || length < 0 {
				return 0, 0, errors.New("invalid reference length")
			}
		}
	}
	if !up {
		// The older bundled reference peer always serves 8 MiB. Accept that
		// full response as the only sample, never charge a second transfer.
		if pilot && length == referenceSize {
			size = length
		}
		if length != size {
			return 0, 0, errors.New("reference server did not honor requested byte count")
		}
		for left := size; left > 0; {
			n, err := io.ReadFull(reader, buf[:min(left, len(buf))])
			if err != nil {
				return 0, 0, err
			}
			left -= n
		}
	}
	return size, time.Since(start), nil
}

// Size the second, representative sample from a small completed pilot rather
// than presuming every link can finish 8 MiB in 15s. A slow pilot that already
// spans the target window suffices. Each direction gets its own budget.
func measureDirection(parent context.Context, up bool, transfer referenceTransfer) (float64, error) {
	ctx, cancel := context.WithTimeout(parent, referenceTimeout)
	defer cancel()
	for size, pilot := pilotSize, true; ; pilot = false {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, span, err := transfer(ctx, up, size, pilot)
		if e := ctx.Err(); e != nil {
			return 0, e
		}
		if err != nil {
			return 0, err
		}
		if span <= 0 || n != size && !(pilot && !up && n == referenceSize) {
			return 0, errors.New("incomplete reference sample")
		}
		rate := float64(n) / span.Seconds()
		if !pilot || span >= referenceWindow || n == referenceSize {
			return rate, nil
		}
		size = int(min(float64(referenceSize-n), max(float64(pilotSize), rate*referenceWindow.Seconds())))
	}
}

func measureEligible(l *Link) bool { return l.Measure && l.Paths[0].Index != 0 }

func measurementCount(t Topology) int {
	n := 0
	for _, l := range t.Links {
		if measureEligible(l) {
			n++
		}
	}
	return n
}

func measureLink(ctx context.Context, key string, transfer referenceTransfer) measurement {
	m := measurement{Key: key}
	for d := range m.Rate {
		m.Rate[d], m.Err[d] = measureDirection(ctx, d == 1, transfer)
	}
	return m
}

func measureAll(ctx context.Context, t Topology, server string, results chan<- measurement) {
	defer close(results)
	buf := make([]byte, 32<<10)
	for _, l := range t.Links {
		if ctx.Err() != nil {
			return
		}
		if !measureEligible(l) {
			continue
		}
		m := measureLink(ctx, l.Key, func(ctx context.Context, up bool, size int, pilot bool) (int, time.Duration, error) {
			return referenceStage(ctx, dial, l.Paths[0], l.mark(), server, up, size, pilot, buf)
		})
		if ctx.Err() != nil {
			return
		}
		select {
		case results <- m:
		case <-ctx.Done():
			return
		}
	}
}

func (d *Controller) applyMeasurement(m measurement) {
	for _, l := range d.topo.Links {
		if l.Key != m.Key || !measureEligible(l) {
			continue
		}
		for dir, rate := range m.Rate {
			if err := m.Err[dir]; err != nil {
				d.note(l.Name + " " + [2]string{"download", "upload"}[dir] + ": " + err.Error())
			} else if rate > 0 {
				l.Base[dir] = rate
			}
		}
		return
	}
}
