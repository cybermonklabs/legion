"""rec.py: every 5 s, production's Dispatch pods and Jobs, and the public /healthz, one line a change. ROLL marks the first Dispatch server or migrate pod with another image than the old one."""
import json,ssl,time,os,urllib.request
H=os.path.dirname(os.path.abspath(__file__));OUT=open(H+'/rec.log','a',buffering=1);last={};rolled=False;OLD='e84ca80b'
def say(*a):print(time.strftime('%H:%M:%S',time.gmtime()),*a,file=OUT)
SA='/var/run/secrets/kubernetes.io/serviceaccount/';API='https://%s:%s/'%(os.environ['KUBERNETES_SERVICE_HOST'],os.environ['KUBERNETES_SERVICE_PORT']);CTX=ssl.create_default_context(cafile=SA+'ca.crt')
def k(_,what):
    q=urllib.request.Request(API+{'pods':'api/v1/namespaces/dispatch/pods','jobs':'apis/batch/v1/namespaces/dispatch/jobs'}[what],headers={'Authorization':'Bearer '+open(SA+'token').read().strip()})
    with urllib.request.urlopen(q,timeout=20,context=CTX) as r:return json.load(r)
end=time.time()+48*3600
while time.time()<end:
    try:
        pods,jobs=k('get','pods'),k('get','jobs')
        if pods is None or jobs is None:say('a read of the cluster failed');time.sleep(5);continue
        open(H+'/alive','w').close();now={}
        for p in pods['items']:
            n=p['metadata']['name'];s=p['status']
            if not n.startswith(('dispatch-','migrate-dispatch','envoy-broker-')) or 'tailnet' in n or 'frontdoor' in n:continue
            img=[c['image'].split('sha256:')[-1][:8] for c in p['spec']['containers'] if 'legion/envoy' in c['image']]
            now[n]=(s.get('phase'),'READY' if any(c['type']=='Ready' and c['status']=='True' for c in s.get('conditions',[])) else 'not ready','ending' if p['metadata'].get('deletionTimestamp') else '',max([c['restartCount'] for c in s.get('containerStatuses',[])] or [0]),img[0] if img else '')
        for j in jobs['items']:
            if 'dispatch' in j['metadata']['name']:s=j['status'];now['job/'+j['metadata']['name']]=(s.get('startTime'),s.get('completionTime'),s.get('succeeded',0),s.get('failed',0),s.get('active',0))
        try:
            with urllib.request.urlopen(os.environ['DISPATCH_URL']+'/healthz',timeout=6) as r:h=json.loads(r.read());now['public healthz']=json.dumps({x:(str(h.get(x))[:8] if 'commit' in x else h.get(x)) for x in ('ok','nats','commit','fleet_commit','schema_version','missing_streams')})
        except Exception as e:now['public healthz']=type(e).__name__
        new=[(n,v[-1]) for n,v in now.items() if isinstance(v,tuple) and n.startswith(('dispatch-','migrate-dispatch')) and not n.startswith('dispatch-merge-window') and v[-1] not in ('',OLD)]
        if new and not rolled:rolled=True;say('ROLL a pod with another image than the old one:',new)
        for n in sorted(set(now)|set(last)):
            if now.get(n)!=last.get(n):say(n,now.get(n,'GONE'))
        last=now
    except Exception as e:say('recorder',type(e).__name__,str(e)[:120])
    time.sleep(5 if rolled else 10)
