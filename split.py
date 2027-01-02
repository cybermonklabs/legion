# Per round: standstill (longest gap between hand-overs around the stop), backlog at its end, drain speed, slowest wait.
import json,glob,re,sys,datetime,statistics as st
iso=lambda s: datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()*1000
run=sys.argv[1]; T={'KILL':[],'TERM':[]}
for f in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/**/server-stops-order.jsonl',recursive=True)):
    d=f.rsplit('/',1)[0]; job=re.search(r'tester-pi-([\w-]+)',f).group(1); H={}; comp=[]
    for z in open(d+'/final-native-journal.jsonl'):
        e=json.loads(z)
        if e.get('type')=='compaction': comp.append(iso(e['timestamp']))
        if e.get('type')!='custom_message': continue
        for w in re.findall(r'-(r\d\d)-n(\d{4})-t\d+',json.dumps(e.get('content'))): H.setdefault(w,iso(e['timestamp']))
    for q in map(json.loads,open(f)):
        r=q['round']; lg={}; bx={}
        for e in q['entries']: lg.setdefault(re.search(r'-n(\d{4})',e['words']).group(1),e['at'])
        for e in q['copies']: bx.setdefault(re.search(r'-n(\d{4})',e['words']).group(1),e['at'])
        g=sorted((H[(r,n)],n) for n in lg if (r,n) in H); stop=q.get('stopAt') or q.get('stoppedAt')
        if len(g)<3: continue
        ts=[t for t,_ in g]; i=max(range(1,len(ts)),key=lambda j:ts[j]-ts[j-1]); a,b=ts[i-1],ts[i]
        wait=sum(1 for n in lg if lg[n]<=b and H.get((r,n),9e15)>=b); slow=max((H[(r,n)]-lg[n])/1000 for n in lg if (r,n) in H)
        end=next((t for t,n in g if t>=b and not any(lg[m]<=t-2000 and H.get((r,m),9e15)>t for m in lg)),ts[-1])
        taken=sum(1 for t in ts if b<=t<=end); rate=taken/max(.5,(end-b)/1000)
        lastbox=max((bx[n] for n in bx if lg.get(n,9e15)<=b),default=0)
        sig=q.get('signal','?'); c=sum(1 for t in comp if ts[0]<=t<=ts[-1])
        T.setdefault(sig,[]).append((( b-a)/1000,wait,rate,slow))
        print(f"{job:13s} {r} {sig} stood still {(b-a)/1000:5.1f}s | waiting then {wait:4d} | taken {rate:5.1f}/s for {(end-b)/1000:5.1f}s | slowest {slow:5.1f}s | compactions {c}")
for k,v in T.items():
    if v: print(k,len(v),'rounds: standstill median %.1f max %.1f over15 %d; backlog median %d max %d; rate median %.0f/s; slowest median %.1f max %.1f over15 %d'%(st.median(x[0] for x in v),max(x[0] for x in v),sum(x[0]>15 for x in v),st.median(x[1] for x in v),max(x[1] for x in v),st.median(x[2] for x in v),st.median(x[3] for x in v),max(x[3] for x in v),sum(x[3]>15 for x in v)))
