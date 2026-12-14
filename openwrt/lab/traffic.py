import concurrent.futures as cf
import http.client as http
import json, statistics, time

def transfer(download):
    conn=http.HTTPConnection("198.19.250.1",8080,timeout=8)
    conn.request("GET","/__down" if download else "/",headers={'Connection':'close'})
    r=conn.getresponse()
    count=0
    while part:=r.read(65536):
        count+=len(part)
    conn.close()
    assert count==(8388608 if download else 1),count

def request(download):
    try:
        transfer(download)
        return 1
    except (http.HTTPException,OSError,AssertionError):
        return 0

def workload(download,n):
    with cf.ThreadPoolExecutor(4) as pool:
        t=time.perf_counter()
        ok=sum(pool.map(request,[download]*n))
        return ok/(time.perf_counter()-t),n-ok

def rtt():
    conn=http.HTTPConnection("198.19.250.1",8080,timeout=5)
    samples=[]
    for i in range(81):
        start=time.perf_counter_ns()
        conn.request("GET","/")
        assert len(conn.getresponse().read())==1
        if i: samples.append((time.perf_counter_ns()-start)/1e6)
    conn.close()
    return statistics.median(samples)

if __name__=='__main__':
    bulk,errors=workload(True,64)
    short,failed=workload(False,512)
    print(json.dumps(dict(mbps=bulk*8*8388608/1e6,rtt_ms=rtt(),http_per_s=short,errors=errors+failed)))
