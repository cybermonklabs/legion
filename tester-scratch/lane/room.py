"""room.py: the two numbers of INFRA-6722's page: the disks of us-west1 (GB, below 52,000) and the running legion-rt Pods (below 400). Exit 0 where both allow a new Job."""
import datetime,json,subprocess,sys,urllib.parse,urllib.request
q=lambda u,h={}:json.load(urllib.request.urlopen(urllib.request.Request(u,headers=h),timeout=20))
tok=q('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',{'Metadata-Flavor':'Google'})['access_token']; now=datetime.datetime.now(datetime.timezone.utc); z=lambda t:t.strftime('%Y-%m-%dT%H:%M:%SZ')
f='metric.type="serviceruntime.googleapis.com/quota/allocation/usage" AND metric.labels.quota_metric="compute.googleapis.com/hyperdisk_balanced_total_storage" AND resource.labels.location="us-west1" AND resource.labels.project_id="theorem-agent-infra"'
try:
    r=q('https://monitoring.googleapis.com/v3/projects/theorem-agent-infra/timeSeries?'+urllib.parse.urlencode({'filter':f,'interval.startTime':z(now-datetime.timedelta(hours=1)),'interval.endTime':z(now)}),{'Authorization':'Bearer '+tok}); p=r['timeSeries'][0]['points'][0]; disks=int(p['value']['int64Value']); at=p['interval']['endTime']
except Exception as e: disks,at=None,repr(e)[:200]
n=subprocess.run('timeout 25 kubectl -n builds get pods --field-selector=status.phase=Running --no-headers 2>/dev/null | grep -c legion-rt',shell=True,capture_output=True,text=True).stdout.strip(); pods=int(n) if n.isdigit() and int(n)>0 else None
ok=disks is not None and disks<52000 and pods is not None and pods<400; print('disks',disks,'at',at,'| legion-rt Pods',pods,'| a Job may start' if ok else '| no new Job'); sys.exit(0 if ok else 1)
