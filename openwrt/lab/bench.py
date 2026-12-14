"""Invoke with baseline or router; each must have /tmp/nmpid in its own PID namespace."""
import subprocess, sys, time, json, statistics, pathlib
def docker(host,*args):
    return subprocess.check_output(['docker','exec','nm-'+host,*args],text=True,timeout=60)
def counters():
    lines=docker(sys.argv[1],'sh','-ec','pid=$(cat /tmp/nmpid); cat /proc/$pid/stat; head -1 /proc/stat; grep VmHWM /proc/$pid/status').splitlines()
    p=lines[0].split()
    s=list(map(int,lines[1].split()[1:9]))
    return (int(p[13])+int(p[14]),sum(s)-s[3]-s[4],sum(s),int(lines[2].split()[1]))
results=[]
for i in range(3):
    a=counters()
    start=time.monotonic()
    item=json.loads(docker('lan','python3','/lab/traffic.py'))
    elapsed=time.monotonic()-start
    b=counters()
    item.update(cpu_one_core=(b[0]-a[0])/elapsed,host_busy_pct=(b[1]-a[1])*100/(b[2]-a[2]),rss_hwm_mib=b[3]/1024)
    results.append({k:round(v,3) for k,v in item.items()})
    print(results[-1],flush=True)
path=pathlib.Path("artifacts/openwrt")
path.mkdir(exist_ok=True,parents=True)
(path/(sys.argv[1]+".json")).write_text(json.dumps(results,indent=2))
print("median", {k:statistics.median(row[k] for row in results) for k in results[0]})
