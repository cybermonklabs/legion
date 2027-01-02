import json,glob,re,sys,datetime
run=sys.argv[1]
def iso(s):
    s=s.replace('Z','+00:00'); m=re.match(r'(.*\.\d{6})\d*(\+.*)',s); s=m.group(1)+m.group(2) if m else s
    return datetime.datetime.fromisoformat(s).timestamp()*1000
hm=lambda a: datetime.datetime.fromtimestamp(a/1000,datetime.timezone.utc).strftime('%H:%M:%S.%f')[:-4]
for b in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-*')):
    fs=glob.glob(b+'/**/server-stops-order.jsonl',recursive=True)
    if not fs or 'relay' in b: continue
    d=fs[0].rsplit('/',1)[0]; S=[]
    O=[json.loads(z) for z in open(fs[0])]
    G=[]
    for z in open(d+'/final-native-journal.jsonl'):
        e=json.loads(z)
        if e.get('type')=='custom_message' and 'in-order' in json.dumps(e.get('content')): G.append(iso(e['timestamp']))
    G.sort()
    for z in open(glob.glob(b+'/evidence/*/services/logs/broker.log')[0]):
        if 'decided a sign-in' not in z or '"session/' not in z: continue
        o=json.loads(z); s=o['sign_in']
        if s.get('hub')=='native': S.append((s['at_ms'],iso(o['time']),s['name'],[k for k in s if 'refus' in k or 'den' in k]))
    print('##',b.split('tester-pi-')[1])
    for q in O:
        E=q['entries']; g=[v for v in G if v>=E[0]['at']][:len(E)]
        gap,frm=max((y-x,x) for x,y in zip(g,g[1:]))
        if gap<6000: continue
        inn=[f'{(a-frm)/1000:+.1f}->{(t-frm)/1000:+.1f}' for a,t,n,r in S if frm-2000<=a<=frm+gap]
        print('  ',q['round'],f'silent {gap/1000:.1f}s from {hm(frm)}; the session signed in (asked->decided, s after the silence began):',inn)
