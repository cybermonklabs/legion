# The slow stops against the bar: each round's slowest message from its first try, what held it, each store's new leader, losses and doubles.
import json,glob,re,sys,datetime,statistics as st,collections
iso=lambda s: datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()*1000
nat=lambda s: datetime.datetime.strptime(s,'%Y/%m/%d %H:%M:%S.%f').replace(tzinfo=datetime.timezone.utc).timestamp()*1000
run=sys.argv[1]; bar=float(sys.argv[2]) if len(sys.argv)>2 else 15; T=collections.defaultdict(list); tot=collections.Counter(); over=[]; jobs=0
for b in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-*')):
    fs=glob.glob(b+'/**/server-stops-order.jsonl',recursive=True)
    if not fs: print('NO ROUNDS',b.rsplit('/',1)[1]); continue
    jobs+=1; d=fs[0].rsplit('/',1)[0]; job=b.split('tester-pi-')[1]; H=collections.defaultdict(list); O={}
    for o in map(json.loads,open(d+'/server-stops-rounds.jsonl')): O.setdefault(o['round'],o)
    newest=0
    for z in open(d+'/final-native-journal.jsonl'):
        e=json.loads(z); newest=max(newest,iso(e['timestamp'])) if 'timestamp' in e else newest
        if e.get('type')!='custom_message': continue
        for card in re.split(r'envoy:\\n',json.dumps(e.get('content'))):
            for r,n,t in set(re.findall(r'-(r\d\d)-n(\d{4})-t(\d+)',card)): H[r,n,t].append(newest)
    A=[json.loads(z) for z in open(d+'/native-answers.jsonl')]; ans={a.get('id'):a for a in reversed(A) if a['what']=='answer'}; lead=[]
    for g in glob.glob(b+'/evidence/*/services/logs/*.log'):
        if not re.fullmatch(r'(nats|native)\d(_again\d*)?',g.rsplit('/',1)[1][:-4]): continue
        for z in open(g,errors='replace'):
            m=re.match(r"\[\d+\] (\S+ \S+) \[\w+\] .*new stream leader for '.*? > (.*?)'",z)
            if m: lead.append((nat(m.group(1)),m.group(2)))
    Q=list(map(json.loads,open(fs[0]))); ends=''
    for g in glob.glob(b+'/*.log'):
        m=re.findall(r'endedBy":"(.{0,260})',open(g,errors='replace').read()); ends=m[-1] if m else ends
    print(f'## {job}: {len(Q)} of 8 rounds'+(f', ended by: {ends}' if ends else ''))
    for q in Q:
        r=q['round']; o=O[r]; key=lambda w: re.search(r'-(r\d\d)-n(\d{4})-t(\d+)',w).groups()
        first={f"{s['number']:04d}":s['firstTry'] for s in q.get('sends',[])}; box={key(c['words']):c['at'] for c in q['copies']}; M=[]
        for e in q['entries']:
            k=key(e['words']); tot['in the log']+=1; g=H.get(k,[])
            tot['never handed over']+=not g; tot['handed over twice']+=len(g)>1
            s=min(first.get(k[1],e['at']),e['at'])
            if g: M.append((g[0]-s,k,s,e['at'],box.get(k),g[0]))
        if not M: print(job,r,'NOTHING HANDED OVER'); continue
        M.sort(reverse=True); ms,k,s,l,x,g=M[0]; G=sorted(m[5] for m in M); gap=max((G[i]-G[i-1] for i in range(1,len(G))),default=0)
        sent=sorted(m[2] for m in M); stop=o.get('signalledAt') or max((t for t in sent if t<=sent[0]+1600),default=sent[0])
        L=sorted({(n,round((t-stop)/1000,1)) for t,n in lead if stop-500<=t<=max(g,stop+20000)},key=lambda v:v[1])
        T[('burst ' if '-b' in job else 'slow ')+('mail ' if 'mail' in job else 'log ')+o['signal']].append((ms/1000,gap/1000))
        line=f"{job:13s} {r} {o['signal']} whole {o.get('wholeBefore','?')} sent {len(M):3d} | slowest {ms/1000:5.1f}s: in the log +{(l-s)/1000:.1f}, mailbox +{((x or l)-l)/1000:.1f}, handed over +{(g-(x or l))/1000:.1f} | nothing came {gap/1000:5.1f}s | over the bar {sum(m[0]>bar*1000 for m in M)}"
        print(line)
        if ms>bar*1000 or len(sys.argv)>3:
            over.append(line); print('     new leaders after the stop:',', '.join(f'{n} +{t}' for n,t in L))
            for a in A:
                if a['what'] in('call-mail','call-list') and stop-9000<=a['at']<=g:
                    z=ans.get(a.get('id')); print(f"     {(a['at']-stop)/1000:+6.1f} {a['what'][5:]} -> "+(f"{(z['at']-a['at'])/1000:.2f}s {z['bytes']}B named {z['waits']}" if z else 'no answer seen'))
for k,v in sorted(T.items()):
    f=[x[0] for x in v]; h=[x[1] for x in v]; print(f"{k}: {len(v)} rounds | slowest message median {st.median(f):.1f} max {max(f):.1f}, over {bar:.0f} s in {sum(x>bar for x in f)} | nothing came median {st.median(h):.1f} max {max(h):.1f}, over {bar:.0f} s in {sum(x>bar for x in h)}")
for b in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-*')):
    for f in glob.glob(b+'/**/native-answers.jsonl',recursive=True):
        A=[json.loads(z) for z in open(f)]; ans={a.get('id'):a for a in reversed(A) if a['what']=='answer'}
        long=sorted((a['what'][5:],round(max(z['waits'])/1000,1)) for a in A if a['what'].startswith('call-') and (z:=ans.get(a.get('id'))) and z['waits'] and max(z['waits'])>2200)
        if long: print('waits over 2.2 s named in',b.split('tester-pi-')[1],long)
print(jobs,'jobs,',sum(len(v) for v in T.values()),'rounds,',dict(tot),'| rounds over the bar:',len(over))
