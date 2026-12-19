"""Run after setup.ps1 with the test daemon active. Only addresses the lab containers."""
import subprocess as sp
import json, time

def call(host,*args):
    return sp.check_output(['docker','exec','nm-'+host,*args],text=True,timeout=35).strip()

def sh(cmd):
    return call('router','sh','-ec',cmd)

def state():
    return json.loads(call('router','cat','/var/run/net-merge/status.json'))

def wait(fn,seconds=18):
    end=time.monotonic()+seconds
    while time.monotonic()<end:
        if fn(): return
        time.sleep(.5)
    raise AssertionError(fn)

def route(host='lan',n=32):
    return set(call(host,'curl','-fsS','--max-time','2','-H','Connection: close','http://198.18.0.1:8080/[1-%d]'%n))

def both_live():
    # The async controller may publish before either initial probe completes.
    raw = sh('cat /var/run/net-merge/status.json 2>/dev/null || true')
    if not raw.strip():
        return False
    status = json.loads(raw)
    links = status.get('links', [])
    return not status.get('error') and len(links) == 2 and all(link['Live'] for link in links)

def start():
    sp.check_call(['docker','exec','-d','nm-router','sh','-c','echo $$ >/tmp/nmpid; exec /tmp/nm >/tmp/nm.log 2>&1'])
    wait(both_live)

def signal(sig):
    sh('kill -'+sig+' $(cat /tmp/nmpid)')

def stop():
    signal('TERM')
    wait(lambda: not sh('nft list tables | grep net_merge || true'))
    assert '2740' not in sh('ip rule')

if __name__=='__main__':
    if not sh('test -s /var/run/net-merge/status.json && echo yes || true'): start()
    else: wait(both_live)
    fw=sh('nft list table inet fw4')
    assert route()==route('router')=={'2','3'}
    print("LAN + local split OK",flush=True)
    call('lan','ping','-c','1','-W','1','10.211.1.2')
    signal('USR2')
    wait(lambda:all(not max(l['Capacity']) for l in state()['links']))
    signal('USR1')
    wait(lambda:state()['measuring'])
    wait(lambda:not state()['measuring'])
    assert all(min(l['Capacity'])>0 for l in state()['links'])
    saved=json.loads(sh('cat /etc/net-merge/learning.json'))
    assert all(min(l['capacity'][0])>0 for l in saved['links'])
    print("bidirectional baseline OK",flush=True)
    conn=sp.Popen(['docker','exec','nm-lan','python3','-u','-c',"""
from http.client import HTTPConnection
import time
c=HTTPConnection('198.18.0.1',8080,timeout=3)
for i in range(22):
 c.request('GET','/')
 print(c.getresponse().read().decode(),flush=True)
 time.sleep(.4)
"""],stdout=sp.PIPE,text=True)
    first=conn.stdout.readline().strip()
    other='3' if first=='2' else '2'
    call('wan'+other,'pkill','-f','^python3 /lab/reference.py [23]$')
    wait(lambda:sum(l['Live'] for l in state()['links'])==1)
    assert route()=={first}
    remaining=conn.communicate(timeout=14)[0].split()
    assert len(remaining)==21 and set(remaining)=={first}
    sp.check_call(['docker','exec','-d','nm-wan'+other,'python3','/lab/reference.py',other])
    wait(lambda:all(l['Live'] for l in state()['links']))
    assert route()=={'2','3'}
    print("failure, established flow, recovery OK",flush=True)
    sh("sed -i 's/\"wwan\",\"up\":true/\"wwan\",\"up\":false/' /tmp/interfaces.json")
    signal('HUP')
    wait(lambda:not state()['links'][1]['Live'])
    assert route()=={'2'}
    sh("sed -i 's/\"wwan\",\"up\":false/\"wwan\",\"up\":true/' /tmp/interfaces.json")
    signal('HUP')
    wait(lambda:state()['links'][1]['Live'])
    stop()
    assert route()=={'2'}
    start()
    assert route()=={'2','3'}
    signal('KILL')
    time.sleep(26)
    assert route()=={'2'}
    start()
    assert route()=={'2','3'}
    signal('USR2')
    wait(lambda:all(not max(l['Capacity']) for l in state()['links']))
    assert fw==sh('nft list table inet fw4')
    print("WAN removal, return, stop, restart, crash expiry, reset, fw4 preservation OK")
