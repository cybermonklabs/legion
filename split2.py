# native rounds: standstill, queue, first page after the new leader, longest wait named to the session and whether it was kept; losses and doubles
import json,glob,re,sys,datetime,statistics as st,collections
iso=lambda s: datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()*1000
run=sys.argv[1]; T=collections.defaultdict(list); sent=lost=twice=0; over=[]; firsts=[]; late=[]
for f in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/**/server-stops-order.jsonl',recursive=True)):
    job=re.search(r'tester-pi-([\w-]+)',f).group(1)
    if 'relay' in job: continue
    d=f.rsplit('/',1)[0]; H=collections.defaultdict(list); O={o['round']:o for o in map(json.loads,open(d+'/server-stops-rounds.jsonl'))}
    for z in open(d+'/final-native-journal.jsonl'):
        e=json.loads(z)
        if e.get('type')!='custom_message': continue
        for w in set(re.findall(r'-(r\d\d)-n(\d{4})-t\d+',json.dumps(e.get('content')))): H[w].append(iso(e['timestamp']))
    A=[json.loads(z) for z in open(d+'/native-answers.jsonl')] if glob.glob(d+'/native-answers.jsonl') else []; ans={a.get('id'):a for a in reversed(A) if a['what']=='answer'}
    for q in map(json.loads,open(f)):
        r=q['round']; o=O.get(r)
        if not o: continue
        lg={}; 
        for e in q['entries']: lg.setdefault(re.search(r'-n(\d{4})',e['words']).group(1),e['at'])
        sent+=len(lg); lost+=sum(1 for n in lg if (r,n) not in H); twice+=sum(1 for n in lg if len(H.get((r,n),[]))>1)
        ts=sorted(H[(r,n)][0] for n in lg if (r,n) in H)
        if len(ts)<3: continue
        i=max(range(1,len(ts)),key=lambda j:ts[j]-ts[j-1]); a,b=ts[i-1],ts[i]; slow=max((H[(r,n)][0]-lg[n])/1000 for n in lg if (r,n) in H)
        T[o['signal']].append(((b-a)/1000,sum(1 for n in lg if lg[n]<=b and H.get((r,n),[9e15])[0]>=b),slow,job+' '+r))
        if (b-a)/1000>15:
            named=[(round((ans[x['id']]['at']-a)/1000,1),max(ans[x['id']]['waits'])/1000) for x in A if x['what']=='call-mail' and a-2500<=x['at']<=b and x.get('id') in ans and ans[x['id']]['waits']]
            nxt=min((x['at'] for x in A if x['what']=='call-mail' and ans.get(x.get('id')) and not ans[x['id']]['waits'] and x['at']>a+1500),default=0)
            over.append((job,r,o['signal'],round((b-a)/1000,1),named,'asked again and answered +%.1f'%((nxt-a)/1000)))
for k,v in sorted(T.items()):
    f=lambda i:[x[i] for x in v]; print(k,len(v),'rounds | nothing came: median %.1f max %.1f, over 15 s in %d | queue then: median %d max %d | slowest: median %.1f max %.1f, over 15 s in %d'%(st.median(f(0)),max(f(0)),sum(x>15 for x in f(0)),st.median(f(1)),max(f(1)),st.median(f(2)),max(f(2)),sum(x>15 for x in f(2))))
print('in the log',sent,'never handed over',lost,'handed over twice',twice)
for x in over: print('  ',x)
