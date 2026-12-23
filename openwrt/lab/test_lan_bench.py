"""Run from any cwd: python3 -m unittest discover -s openwrt/lab -p test_lan_bench.py"""
import json
import pathlib
import subprocess as sp
import sys
import unittest
from unittest.mock import patch

import check as docker_check

import lan_bench as bench


class Measurement(unittest.TestCase):
    def test_percentile(self):
        v = bench.latency([{'ms': n} for n in range(1, 21)] + [{'error': 'Timeout'}])
        self.assertEqual((v['p95_ms'], v['errors'], v['few_samples']), (19, 1, False))
        self.assertIsNone(bench.latency([])['p95_ms'])

    def test_softirq(self):
        self.assertEqual(bench.cpu_delta(bench.cpu_line("cpu  3 0 5 2 0 0 3 0 3 0"),
                                        bench.cpu_line("cpu  3 0 7 7 1 0 5 0 3 0")),
                         {'softirq_ticks': 2, 'total_ticks': 10,
                          'softirq_pct': 20.0, 'busy_pct': 40.0})
        self.assertIsNone(bench.cpu_delta([1]*8, [0]*8))

    def test_docker_readiness_waits_for_both_initial_probes(self):
        for raw, ready in [('', False), ('{"links":[]}', False),
                           ('{"links":[{"Live":true},{"Live":false}]}', False),
                           ('{"links":[{"Live":true},{"Live":true}]}', True)]:
            with self.subTest(raw=raw), patch.object(docker_check, 'sh', return_value=raw):
                self.assertEqual(docker_check.both_live(), ready)

    def test_budget_refuses_before_network(self):
        script = pathlib.Path(bench.__file__)
        p = sp.run([sys.executable, script, 'load', '--host', '127.0.0.1', '--label', 'none',
                    '--flows', '8', '--direction', 'both'], capture_output=True)
        self.assertEqual(p.returncode, 2)
        self.assertIn(b'128 MiB', p.stderr)


class Loopback(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        here = pathlib.Path(bench.__file__).parent
        # Acquire an ephemeral port in the serving process, not by bind-then-release.
        cls.proc = sp.Popen([sys.executable, '-u', '-c', """
import runpy, sys
from http.server import ThreadingHTTPServer
base = ThreadingHTTPServer.server_activate
def activate(self):
    base(self)
    print(self.server_port, flush=True)
ThreadingHTTPServer.server_activate = activate
sys.argv = [sys.argv[1], 'test-peer', '127.0.0.1', '0']
runpy.run_path(sys.argv[0], run_name='__main__')
""", str(here/'reference.py')], stdout=sp.PIPE, text=True)
        cls.addClassCleanup(cls.close)
        cls.port = cls.proc.stdout.readline().strip()
        if not cls.port.isdigit():
            raise RuntimeError("loopback reference server could not bind")
        cls.cmd = [sys.executable, str(here/'lan_bench.py')]

    @classmethod
    def close(cls):
        cls.proc.terminate()
        cls.proc.wait(timeout=5)
        cls.proc.stdout.close()

    def run_cli(self, mode, *args):
        p = sp.run(self.cmd+[mode, '--host', '127.0.0.1', '--port', self.port,
                            '--label', 'smoke', '--interval-ms', '100', *args],
                   stdin=sp.DEVNULL, capture_output=True, text=True, timeout=20)
        self.assertEqual(p.returncode, 0, p.stderr+p.stdout)
        return json.loads(p.stdout)

    def test_load_cli(self):
        for direction, n in [('up',1), ('down',1), ('both',2)]:
            with self.subTest(direction=direction):
                r = self.run_cli('load', '--direction', direction, '--flows', str(n),
                                 '--idle-samples', '1')
                self.assertTrue(r['complete'])
                self.assertTrue(all(s['bytes'] == bench.BLOCK and s['peer'] == 'test-peer'
                                    for s in r['streams']))
                self.assertEqual(len(r['streams']), n*(2 if direction=='both' else 1))
                self.assertTrue(all(x > 0 for x in r['goodput_mbps'].values()))
                self.assertEqual(r['idle_http']['errors'], 0)
                self.assertIsNone(r['router_cpu'])
                self.assertEqual(r['bidirectional_overlap'] is not None, direction=='both')

    def test_repeated_new_flows(self):
        r = self.run_cli('load', '--flows', '2', '--connections-per-worker', '3', '--idle-samples', '1')
        self.assertEqual(len(r['streams']), 6)
        self.assertEqual(sum(s['bytes'] for s in r['streams']), 6*bench.BLOCK)
        self.assertEqual(r['short_learning_window'], r['elapsed_s'] < 8)
        proc = sp.run(self.cmd+['load','--host','127.0.0.1','--label','cap','--flows','2',
                               '--connections-per-worker','5'], capture_output=True, text=True)
        self.assertEqual(proc.returncode, 2)
        self.assertIn('80 MiB', proc.stderr)

    def test_watch_cli(self):
        r = self.run_cli('watch', '--seconds', '1')
        self.assertGreaterEqual(r['http']['attempts'], 1)
        self.assertEqual({p['peer'] for p in r['probes']}, {'test-peer'})
        self.assertIsNone(r['operator_mark_s'])


if __name__ == '__main__':
    unittest.main()
