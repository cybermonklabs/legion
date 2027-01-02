# For each round on native: the slowest message (log, mailbox, handed over), and each call and answer of the session in between.
import json,glob,re,sys,datetime
run=sys.argv[1]; only=sys.argv[2] if len(sys.argv)>2 else None; full=len(sys.argv)>3
def iso(s):
    s=s.replace('Z','+00:00'); m=re.match(r'(.*\.\d{6})\d*(\+.*)',s); s=m.group(1)+m.group(2) if m else s
    return datetime.datetime.fromisoformat(s).timestamp()*1000
def nat(s): return datetime.datetime.strptime(s+'+0000','%Y/%m/%d %H:%M:%S.%f%z').timestamp()*1000
hm=lambda a: datetime.datetime.fromtimestamp(a/1000,datetime.timezone.utc).strftime('%H:%M:%S.%f')[:-4]
def waitsin(o,at=''):
    out=[]
    for k,v in o.items():
        if k=='retry_after_ms': out.append(v)
        elif isinstance(v,str):
            out+= [int(x) for x in re.findall(r'"retry_after_ms":(\d+)',v)]
    return out
tot=[]
for b in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-*')):
    name=b.split('tester-pi-')[1]
    if 'relay' in name or (only and only not in name): continue
    fs=glob.glob(b+'/**/server-stops-order.jsonl',recursive=True)
    if not fs: continue
    d=fs[0].rsplit('/',1)[0]; G={}
    for z in open(d+'/final-native-journal.jsonl'):
        e=json.loads(z)
        if e.get('type')!='custom_message': continue
        for w in set(re.findall(r'HOST-RECORDS-in-order-[0-9a-f]+-r\d\d-n\d{4}-t\d+',json.dumps(e.get('content')))): G.setdefault(w,iso(e['timestamp']))
    af=d+'/native-answers.jsonl'; A=[json.loads(z) for z in open(af)] if glob.glob(af) else []
    call={a.get('id'):a for a in A if str(a.get('what','')).startswith('call-')}
    ans={a.get('id'):a for a in reversed(A) if a.get('what')=='answer'}; lost=[a for a in A if a.get('what')=='watcher']
    S=[]
    for z in open(glob.glob(b+'/evidence/*/services/logs/broker.log')[0]):
        if 'decided a sign-in' in z and '"session/' in z:
            o=json.loads(z)
            if o['sign_in'].get('hub')=='native': S.append(iso(o['time']))
    lead=[]
    for g in glob.glob(b+'/evidence/*/services/logs/*.log'):
        n=g.rsplit('/',1)[1][:-4]
        if not re.fullmatch(r'(nats|native)\d',n): continue
        for z in open(g,errors='replace'):
            m=re.match(r"\[\d+\] (\S+ \S+) \[\w+\] .*new stream leader for '.*? > (.*?)'",z)
            if m: lead.append((nat(m.group(1)),m.group(2)))
    lead.sort()
    R={}
    for z in open(d+'/server-stops-rounds.jsonl'):
        o=json.loads(z); R.setdefault(o['round'],o)
    print('##',name,'calls',len(call),'answers',len(ans),'other',sorted({a['what'] for a in A if a['what'] not in('answer','live') and not a['what'].startswith('call-')}))
    for q in map(json.loads,open(fs[0])):
        o=R[q['round']]; E=q['entries']; C={c['words']:c['at'] for c in q['copies']}
        L=[(G[e['words']]-e['at'],e) for e in E if e['words'] in G]
        if not L: continue
        ms,e=max(L,key=lambda v:v[0]); h=G[e['words']]; cp=C.get(e['words'])
        n=o.get('writtenBefore',0); st=(q['copies'] or E) if 'mail' in name else E; stop=st[max(0,n-1)]['at']
        first=next(((t,s) for t,s in lead if t>stop and s==('ENVOY_MAILBOXES' if 'mail' in name else 'ENVOY_NOTIFICATIONS')),None)
        tot.append((ms,name,q['round'],o['signal'],cp-e['at'] if cp else None,h-cp if cp else None))
        print(f"  {q['round']} {o['signal']} {o['leader']} stop~{hm(stop)} new leader {(first[0]-stop)/1000:.1f}s | slowest {ms/1000:.1f}s: log {hm(e['at'])}, mailbox +{(cp-e['at'])/1000:.1f}s, handed over +{(h-cp)/1000:.1f}s | signed in at {[round((t-stop)/1000,1) for t in S if stop-500<t<=h]}" if first and cp else f"  {q['round']} {o['signal']} slowest {ms/1000:.1f}s {hm(e['at'])} mailbox {cp and (cp-e['at'])/1000}")
        if not A: continue
        for a in sorted((a for a in A if str(a.get('what','')).startswith('call-') and stop-1000<=a['at']<=h+200),key=lambda a:a['at']):
            if a['what'] in('call-heartbeat','call-receipt') and not full: continue
            r=ans.get(a.get('id')); w=r['waits'] if r else []
            if not full and len([1])>0 and r and not w and r['at']-a['at']<300 and (r['bytes']<400): continue
            print(f"       {(a['at']-stop)/1000:+6.1f}s {a['what'][5:]:9s} -> "+(f"{(r['at']-a['at'])/1000:.2f}s {r['bytes']} B wait {w} {json.dumps({k:v for k,v in r['said'].items() if k not in('request_id','retry_after_ms')})[:190]}" if r else 'NO ANSWER'))
print('\nslowest first'); 
for v in sorted(tot,reverse=True)[:12]: print('  ',f'{v[0]/1000:.1f}s',v[1],v[2],v[3],'log->mailbox',v[4] and round(v[4]/1000,1),'mailbox->handed',v[5] and round(v[5]/1000,1))
K=[v[0] for v in tot if v[3]=='KILL']; T=[v[0] for v in tot if v[3]=='TERM']
for n,V in(('KILL',K),('TERM',T)):
    V.sort()
    if V: print(n,len(V),'rounds; slowest message: median',round(V[len(V)//2]/1000,1),'max',round(V[-1]/1000,1),'over 15 s:',sum(x>15000 for x in V))
