"""Isolated lab: validate Game Mode and admission under a burst."""
import json
import subprocess
import time
from check import sh, start, state, stop, wait, call

server = """
import socket,sys
s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM)
s.bind(('198.19.250.1',9000))
while True:
    _,peer=s.recvfrom(32)
    s.sendto(sys.argv[1].encode(),peer)
"""
client = """
import socket
count=0
for _ in range(40):
    with socket.socket(socket.AF_INET,socket.SOCK_DGRAM) as s:
        s.settimeout(1)
        s.sendto(b'test',('198.19.250.1',9000))
        count+=s.recvfrom(32)[0] in (b'2',b'3')
print(count)
"""
if __name__=='__main__':
    if sh('test -f /var/run/net-merge/status.json && echo yes || true'):
        stop()
    cfg=json.loads(sh('cat /tmp/config.json'))
    sh('cp /tmp/config.json /tmp/udp-backup')
    try:
        cfg['values']['main'].update(game='1',udp_max='16',udp_timeout='12',mode='auto')
        call('router','python3','-c','import sys;open("/tmp/config.json","w").write(sys.argv[1])',json.dumps(cfg))
        for n in ['2','3']:
            subprocess.check_call(['docker','exec','-d','nm-wan'+n,'timeout','25','python3','-c',server,n])
        start()
        wait(lambda: state()['counts'])
        assert call('lan','python3','-c',client)=='40'
        wait(lambda: sum(l['UDP'] for l in state()['links'])>0)
        seen=[l['UDP'] for l in state()['links']]
        print("UDP tagged",seen,"of 40")
        assert max(seen)==16 and min(seen)==0
        wait(lambda:sum(l['UDP'] for l in state()['links'])==0,25)
        print("timeout OK")
    finally:
        sh('cp /tmp/udp-backup /tmp/config.json')
        if sh('test -f /var/run/net-merge/status.json && echo yes || true'):
            stop()
