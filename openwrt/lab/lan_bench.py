"""Bounded Net Merge LAN benchmark. Use only with your own lab/reference.py endpoint."""
import argparse
import concurrent.futures as cf
import datetime as dt
import http.client as http
import ipaddress
import json
import math
import re
import statistics
import subprocess as sp
import sys
import threading
import time

BLOCK = 8 << 20  # fixed response size of the project's lab/reference.py
CHUNK = bytes(64 << 10)
CLOCK = time.perf_counter  # monotonic, higher resolution on Windows Python before 3.13
ERRORS = (OSError, http.HTTPException, ValueError)


def number(low, high):
    def parse(s):
        v = int(s)
        if not low <= v <= high:
            raise argparse.ArgumentTypeError(f"expected {low}..{high}")
        return v
    return parse


def ipv4(s):
    try:
        a = ipaddress.IPv4Address(s)
    except ValueError as exc:
        raise argparse.ArgumentTypeError(str(exc)) from exc
    if a.is_multicast or a.is_unspecified or a.is_reserved:
        raise argparse.ArgumentTypeError("supply the unicast address of your reference server")
    return str(a)


def alias(s):
    if not re.fullmatch(r'[a-zA-Z0-9_][a-zA-Z0-9_.@-]{0,126}', s):
        raise argparse.ArgumentTypeError("use a known SSH host alias or user@host")
    return s


def probe(a):
    """A NEW TCP connection plus a small HTTP response, not ICMP or wire RTT."""
    started = CLOCK()
    c = http.HTTPConnection(a.host, a.port, timeout=a.probe_timeout)
    try:
        c.request("GET", "/", headers={"Connection": "close"})
        r = c.getresponse()
        body = r.read(129)
        if r.status != 200 or not 1 <= len(body) <= 128:
            raise ValueError("invalid reference ID response")
        return {"ms": (CLOCK() - started)*1000, "peer": body.decode('ascii').strip()}
    except ERRORS as e:
        return {"error": type(e).__name__}
    finally:
        c.close()


def latency(rows):
    samples = sorted(r['ms'] for r in rows if 'ms' in r)
    return {"attempts": len(rows), "errors": len(rows)-len(samples),
            "median_ms": statistics.median(samples) if samples else None,
            "p95_ms": samples[math.ceil(.95*len(samples))-1] if samples else None,
            "few_samples": len(samples) < 20}


def collect(a, started, stop, rows):
    while not stop.is_set():
        t = CLOCK()
        row = probe(a)
        rows.append(dict(start_s=t-started, end_s=CLOCK()-started, **row))
        stop.wait(max(0.0, a.interval_ms/1000-(CLOCK()-t)))


def transfer(a, direction, gate):
    c = http.HTTPConnection(a.host, a.port, timeout=a.io_timeout)
    done = 0
    error = None
    gate.wait()
    start = CLOCK()
    peer = None
    try:
        # Identify the path on this very socket; subsequent blocks stay on it.
        c.request('GET', '/')
        r = c.getresponse()
        body = r.read(129)
        if r.status != 200 or r.will_close or not 1 <= len(body) <= 128:
            raise ValueError("reference endpoint must support keep-alive")
        peer = body.decode('ascii').strip()
        for _ in range(a.blocks):
            if c.sock is None:
                raise ValueError("bulk socket did not persist")
            if direction == 'up':
                c.putrequest('POST', '/__up')
                c.putheader('Content-Length', str(BLOCK))
                c.endheaders()
                for _ in range(BLOCK // len(CHUNK)):
                    c.send(CHUNK)
                r = c.getresponse()
                if r.status != 204 or r.read(1):
                    raise ValueError("invalid upload acknowledgement")
            else:
                c.request('GET', '/__down?bytes=8388608')
                r = c.getresponse()
                if r.status != 200 or r.getheader('Content-Length') != str(BLOCK):
                    raise ValueError("unexpected reference download size/status")
                n = 0
                while n < BLOCK:
                    data = r.read(min(len(CHUNK), BLOCK-n))
                    if not data:
                        raise ValueError("short download")
                    n += len(data)
            done += BLOCK
    except ERRORS as e:
        error = type(e).__name__ + ": " + str(e)
    finally:
        c.close()
    return dict(direction=direction, bytes=done, error=error, peer=peer,
                start=start, end=CLOCK())


def transfer_series(a, direction, gate):
    """Each transfer creates a fresh TCP connection. Never extend the byte budget."""
    streams = []
    for _ in range(a.connections_per_worker):
        stream = transfer(a, direction, gate)
        streams.append(stream)
        if stream['error']:
            break
    return streams


def cpu_line(s):
    fields = next(v.split() for v in s.splitlines() if v.startswith('cpu '))
    vals = list(map(int, fields[1:9]))  # no guest ticks (already included in user)
    if len(vals) != 8:
        raise ValueError("incomplete /proc/stat")
    return vals


def router(a):
    if not a.router:
        return None
    r = sp.run(["ssh", "-n", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
                "-o", "ConnectTimeout=4", a.router, "cat /proc/stat"],
               capture_output=True, text=True, check=True, timeout=6)
    return cpu_line(r.stdout)


def cpu_delta(x, y):
    if x is None or y is None:
        return None
    ds = [b-a for a, b in zip(x, y)]
    total = sum(ds)
    if min(ds) < 0 or not total:
        return None
    return dict(softirq_ticks=ds[6], total_ticks=total, softirq_pct=100*ds[6]/total,
                busy_pct=100*(total-ds[3]-ds[4])/total)


def load(a):
    dirs = ['down', 'up'] if a.direction == 'both' else [a.direction]
    workers = [d for d in dirs for _ in range(a.flows)]
    first = probe(a)
    if 'error' in first:
        raise ValueError("no valid reference server response before test: " + first['error'])
    idle = []
    for i in range(a.idle_samples):
        if i:
            time.sleep(a.interval_ms/1000)
        idle.append(probe(a))
    before = router(a)
    gate, stop = threading.Event(), threading.Event()
    with cf.ThreadPoolExecutor(max_workers=len(workers)) as pool:
        fs = [pool.submit(transfer_series, a, d, gate) for d in workers]
        start = CLOCK()
        rows = []
        thread = threading.Thread(target=collect, args=(a, start, stop, rows))
        gate.set()
        thread.start()
        try:
            streams = [s for f in fs for s in f.result()]
            stop.set()
            after = router(a)
        finally:
            stop.set()
            thread.join()
    end = max(f['end'] for f in streams)
    for f in streams:
        f['start'] -= start
        f['end'] -= start
    elapsed = end-start
    # Exclude probes straddling the transfer window from percentiles, but report
    # their failures separately so a timeout at the phase boundary stays visible.
    window = [r for r in rows if r['end_s'] <= elapsed]
    overlap = None
    if len(dirs) == 2:
        # Span in which at least one up stream and one down stream are active;
        # a fixed-byte phase normally has a single-direction tail on asymmetric WANs.
        lo = max(min(f['start'] for f in streams if f['direction'] == d) for d in dirs)
        hi = min(max(f['end'] for f in streams if f['direction'] == d) for d in dirs)
        overlap = dict(seconds=max(0, hi-lo),
                       http=latency([r for r in window if lo <= r['start_s'] and r['end_s'] <= hi]))
    rates = {d: 8*sum(f['bytes'] for f in streams if f['direction'] == d)/elapsed/1e6
             for d in dirs}
    result = dict(mode="load", direction=a.direction, flows_per_direction=a.flows,
                  blocks_per_flow=a.blocks, connections_per_worker=a.connections_per_worker,
                  short_learning_window=elapsed < 8.0, elapsed_s=elapsed, goodput_mbps=rates,
                  complete=all(not f['error'] for f in streams), idle_http=latency(idle),
                  loaded_http=latency(window), probe_boundary=latency(rows[len(window):]),
                  interval_ms=a.interval_ms, probe_timeout_s=a.probe_timeout,
                  io_timeout_s=a.io_timeout, bidirectional_overlap=overlap, router_cpu=cpu_delta(before, after),
                  streams=streams, probes=rows)
    return result


def watch(a):
    """Record new-flow successes/failures around a manual WAN event."""
    t0 = CLOCK()
    mark = []
    def read_mark():
        if sys.stdin.readline():
            mark.append(CLOCK()-t0)
    if sys.stdin.isatty():
        print("Press Enter when you disconnect the test WAN (optional).", file=sys.stderr)
        threading.Thread(target=read_mark, daemon=True).start()
    rows, stop = [], threading.Event()
    timer = threading.Timer(a.seconds, stop.set)
    timer.start()
    try:
        collect(a, t0, stop, rows)
    finally:
        timer.cancel()
    t = mark[0] if mark else None
    good = [r for r in rows if t is not None and r['start_s'] >= t and 'ms' in r]
    return dict(mode='watch', seconds=a.seconds, interval_ms=a.interval_ms,
                probe_timeout_s=a.probe_timeout, operator_mark_s=t,
                next_new_success_after_mark_s=good[0]['end_s']-t if good else None,
                http=latency(rows), probes=rows)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('mode', choices=['load', 'watch'])
    p.add_argument('--host', type=ipv4, required=True, help='numeric IPv4 of your own test endpoint')
    p.add_argument('--port', type=number(1,65535), default=8080)
    p.add_argument('--label', required=True, help='operator-selected scenario; does NOT configure a WAN')
    p.add_argument('--direction', choices=['down','up','both'], default='down')
    p.add_argument('--flows', type=number(1,16), default=1)
    p.add_argument('--blocks', type=number(1,32), default=1, help='8 MiB per block per flow')
    p.add_argument('--connections-per-worker', type=number(1,128), default=1,
                   help='sequential NEW TCP connections per worker (single direction only)')
    p.add_argument('--interval-ms', type=number(100,5000), default=250)
    p.add_argument('--probe-timeout', type=number(1,10), default=2)
    p.add_argument('--io-timeout', type=number(1,120), default=15)
    p.add_argument('--idle-samples', type=number(1,100), default=20)
    p.add_argument('--seconds', type=number(1,300), default=30, help='watch duration')
    p.add_argument('--router', type=alias, help='optional read-only SSH /proc/stat sampling for load')
    p.add_argument('--budget-mib', type=number(8,1024), default=64, help='maximum bulk payload per invocation')
    a = p.parse_args()
    if a.mode == 'load' and a.connections_per_worker != 1 and a.direction == 'both':
        p.error('use one direction for repeated NEW connections (bidirectional overlap measures continuous streams)')
    mib = 8*a.blocks*a.flows*a.connections_per_worker*(2 if a.direction == 'both' else 1)
    if a.mode == 'load' and mib > a.budget_mib:
        p.error(f'case needs {mib} MiB synthetic payload; budget is {a.budget_mib} MiB')
    stamp = dt.datetime.now(dt.timezone.utc).isoformat()
    try:
        result = load(a) if a.mode == 'load' else watch(a)
    except (OSError, ValueError, StopIteration, sp.SubprocessError) as e:
        p.exit(1, f'benchmark failed: {e}\n')
    print(json.dumps(dict(schema=1, start_utc=stamp, label=a.label, **result), allow_nan=False))
    return int(not result.get('complete', True))

if __name__ == '__main__':
    sys.exit(main())
