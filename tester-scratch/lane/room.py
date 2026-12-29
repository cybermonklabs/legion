"""room.py: the two numbers of INFRA-6722's page: the disks of us-west1 (GB, below 52,000) and the running legion-rt Pods (below the number that the page gives now, read again every 3 minutes). Exit 0 where both allow a new Job."""
import datetime,json,subprocess,sys,urllib.parse,urllib.request
q=lambda u,h={}:json.load(urllib.request.urlopen(urllib.request.Request(u,headers=h),timeout=20))
tok=q('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',{'Metadata-Flavor':'Google'})['access_token']; now=datetime.datetime.now(datetime.timezone.utc); z=lambda t:t.strftime('%Y-%m-%dT%H:%M:%SZ')
f='metric.type="serviceruntime.googleapis.com/quota/allocation/usage" AND metric.labels.quota_metric="compute.googleapis.com/hyperdisk_balanced_total_storage" AND resource.labels.location="us-west1" AND resource.labels.project_id="theorem-agent-infra"'
try:
    r=q('https://monitoring.googleapis.com/v3/projects/theorem-agent-infra/timeSeries?'+urllib.parse.urlencode({'filter':f,'interval.startTime':z(now-datetime.timedelta(hours=1)),'interval.endTime':z(now)}),{'Authorization':'Bearer '+tok}); p=r['timeSeries'][0]['points'][0]; disks=int(p['value']['int64Value']); at=p['interval']['endTime']
except Exception as e: disks,at=None,repr(e)[:200]
n=subprocess.run('timeout 25 kubectl -n builds get pods --field-selector=status.phase=Running --no-headers 2>/dev/null | grep -c legion-rt',shell=True,capture_output=True,text=True).stdout.strip(); pods=int(n) if n.isdigit() and int(n)>0 else None
import os,re,time
pg='/legion/scratch/tmp/infra9586-tester-next-XAoNBp/lane/limits.md'
if not os.path.exists(pg) or time.time()-os.path.getmtime(pg)>180:
    t=subprocess.run(['timeout','15','dispatch','doc-read','--issue','INFRA-6722','--artifact','ci-lanes-md'],capture_output=True,text=True).stdout
    if 'legion-rt' in t: open(pg+'.new','w').write(t); os.replace(pg+'.new',pg)
t=open(pg).read(); m=re.search(r'fewer than \*\*([0-9,]+)\*\* `legion-rt`',t); limit=int(m[1].replace(',','')) if m else 200; d=re.search(r'the disks below \*\*([0-9,]+) GB\*\*',t); dl=int(d[1].replace(',','')) if d else 52000
ok=disks is not None and disks<dl and pods is not None and pods<limit; print('disks',disks,'at',at,'| legion-rt Pods',pods,'of',limit,'| a Job may start' if ok else '| no new Job'); sys.exit(0 if ok else 1)
