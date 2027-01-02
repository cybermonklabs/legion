import json,glob,re,sys,datetime
run=sys.argv[1]; want=sys.argv[2:] 
def ts(s): return datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()*1000
def hm(a): return datetime.datetime.fromtimestamp(a/1000,datetime.timezone.utc).strftime('%H:%M:%S.%f')[:-3]
for f in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/*/**/server-stops-order.jsonl',recursive=True)):
    d=f.rsplit('/',1)[0]; job=f.split('/run-')[1].split('/')[1][7:]
    R={json.loads(z)['round']:json.loads(z) for z in open(d+'/server-stops-rounds.jsonl')}
    given={}; 
    for z in open(d+'/final-native-journal.jsonl'):
        e=json.loads(z)
        if e.get('type')!='custom_message': continue
        c=e.get('content'); c=c if isinstance(c,str) else '\n'.join(b.get('text','') for b in (c or []) if isinstance(b,dict))
        for v in re.findall(r'HOST-RECORDS-in-order-[0-9a-f]+-r\d\d-n\d{4}-t\d+',c): given.setdefault(v,ts(e['timestamp']))
    print('##',job)
    for o in map(json.loads,open(f)):
        cop={e['words']:e['at'] for e in o['copies']}
        L=[(e['at'],cop.get(e['words']),given.get(e['words'])) for e in o['entries']]
        L=[v for v in L if v[2] and (v[1] or not o['copies'])]
        slow=max(L,key=lambda v:v[2]-v[0])
        m=lambda a: sorted(a)[len(a)//2]/1000
        g=sorted(v[2] for v in L); gaps=[(b-a,a) for a,b in zip(g,g[1:])]; gp=max(gaps)
        k=R[o['round']]
        line=f"  {o['round']} {k['signal']} {k['leader']} n={len(L)} slowest {(slow[2]-slow[0])/1000:.1f}s logged {hm(slow[0])}"
        if slow[1]: line+=f" ->mailbox +{(slow[1]-slow[0])/1000:.1f}s ->given +{(slow[2]-slow[1])/1000:.1f}s | median ->mailbox {m([v[1]-v[0] for v in L]):.1f}s ->given {m([v[2]-v[1] for v in L]):.1f}s"
        else: line+=f" ->given {m([v[2]-v[0] for v in L]):.1f}s median"
        line+=f" | longest silence of the program {gp[0]/1000:.1f}s from {hm(gp[1])}"
        print(line)
