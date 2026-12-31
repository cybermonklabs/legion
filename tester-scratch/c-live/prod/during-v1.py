"""during.py <since> [until]: production's sends by pod, the longest pauses between two sends, every take of the hold with its delay, the migrate Job's lock lines, NATS and outbox warnings."""
import json,subprocess,sys,re,datetime as D,concurrent.futures as F
S=sys.argv[1];U=sys.argv[2] if len(sys.argv)>2 else D.datetime.utcnow().strftime('%Y-%m-%dT%H:%M:%SZ')
B=f'resource.type="k8s_container" AND resource.labels.cluster_name="dispatch" AND resource.labels.namespace_name="dispatch" AND timestamp>="{S}" AND timestamp<="{U}"'
def q(f,n):
    r=subprocess.run(['gcloud','logging','read',B+' AND '+f,'--project','theorem-agent-infra','--limit',str(n),'--order','asc','--format','json'],capture_output=True,text=True,timeout=170)
    if r.returncode:print('READ FAILED',r.stderr[:300]);return []
    return json.loads(r.stdout or '[]')
def t(x):return D.datetime.fromisoformat(re.sub(r'(\.\d{6})\d*Z?$',r'\1',x.rstrip('Z')))
W='resource.labels.pod_name:"dispatch-worker"'
with F.ThreadPoolExecutor(5) as e:
    sent,hold,mig,warn,job=[e.submit(q,*a) for a in ((W+' AND "dispatch outbox: sent batch"',20000),('"publisher hold"',60),('resource.labels.pod_name:"migrate-dispatch"',3000),(W+' AND (textPayload:"level=WARN" OR textPayload:"level=ERROR") AND (textPayload:"outbox" OR textPayload:"nats")',400),('textPayload:"pgmigrate" AND (textPayload:"lock" OR textPayload:"retry")',60))]
    sent,hold,mig,warn,job=[f.result() for f in (sent,hold,mig,warn,job)]
pods={};rows=[]
for x in sent:
    m=re.search(r'sent=(\d+) published=(\d+).*?started=(\S+)',x['textPayload']);p=x['resource']['labels']['pod_name'][-15:];a=pods.setdefault(p,[0,0,0,x['timestamp'],0]);a[0]+=1;a[1]+=int(m[1]);a[2]+=int(m[2]);a[4]=x['timestamp'];rows.append((t(x['timestamp']),p))
print(f'== sends {S} to {U}');[print('  ',p,f'{a[0]} passes, sent {a[1]}, published {a[2]}, {a[3][11:19]} to {a[4][11:19]}') for p,a in pods.items()]
g=sorted((((b[0]-a[0]).total_seconds(),a[0].strftime('%H:%M:%S'),a[1],b[1]) for a,b in zip(rows,rows[1:])),reverse=True)[:5];print('   longest pauses between two passes, s:',[(round(x[0],2),)+x[1:] for x in g])
print('== takes');rel=None
for x in hold:
    s=x['textPayload'];p=x['resource']['labels']['pod_name'][-15:]
    if 'took the' in s:
        st=t(re.search(r'started=(\S+)',s)[1]);print('   take ',st.strftime('%H:%M:%S.%f')[:-3],p,'after',f'{(st-rel).total_seconds():.3f} s' if rel else 'no release in this window')
    else:
        m=re.search(r'stopped=(\S+)',s);rel=t(m[1]) if m else t(x['timestamp']);print('   end  ',rel.strftime('%H:%M:%S.%f')[:-3],p,re.search(r'msg="([^"]*)"',s)[1],(re.search(r'reason=("[^"]*"|\S+)',s) or [''])[0])
print('== migrate Job',len(mig),'lines');txt=[(x['timestamp'][11:19],x.get('textPayload') or json.dumps(x.get('jsonPayload'))) for x in mig]
for a in ([l for l in txt if re.search(r'lock|gave up|given up|retry|timed? ?out|level=ERROR|deadlock|cancel|blocked',l[1],re.I)][:15]+txt[-2:]):print('  ',a[0],a[1][:260])
for x in job:print('   * ',x['timestamp'][11:19],x['resource']['labels']['pod_name'],x['textPayload'][:240])
c={}
for x in warn:k=re.sub(r'time=\S+ |instance=\S+|\d{6,}|[0-9a-f]{8}-[0-9a-f-]{27}','',x['textPayload'])[:200];c.setdefault(k,[0,x['timestamp'][11:19],'']);c[k][0]+=1;c[k][2]=x['timestamp'][11:19]
print('== warnings of the workers on NATS or the outbox');[print('  ',v[0],v[1],v[2],k) for k,v in sorted(c.items(),key=lambda z:-z[1][0])[:14]]
