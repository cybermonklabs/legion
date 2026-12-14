import json, collections, re, sys
exec(open('/legion/scratch/tmp/witness-classify.py').read())
S=open('/legion/scratch/tmp/l3830-current').read().strip()
inp=json.load(open(f'{S}/jobs/wi3/out/witness-inputs.json'))
PREV='bd820770ac4475b2a67483b2efa509722a8e97ec'; CUR='35c6abfc82f7a08a3c7faf0069d9d4bcd23008f2'
ew={}; cw={}
for i in inp['inputs']:
    p=i['previous_writings'][PREV]; c=i['current_writings'][CUR]
    ew[i['name']]=set(x.strip('\n') for x in (p['live'],p['headless']))
    cw[i['name']]=set(x.strip('\n') for x in (c['live'],c['headless']))
def unq(s):
    try: return json.loads('"'+s+'"')
    except Exception: return s
cells=[]
for k in range(4):
    for row in ('TestAWriterChangeCrossesWhileBothBuildsServe','TestAWriterChangeCrossesACutover'):
        acts={}; outs=collections.defaultdict(list)
        for line in open(f'v{k}/out/{row}.jsonl'):
            e=json.loads(line); n=e.get('Test')
            if not n: continue
            if e.get('Action')=='output': outs[n].append(e['Output'])
            elif e.get('Action') in ('pass','fail','skip'): acts[n]=e['Action']
        for n,a in acts.items():
            c=parse(n) if n.count('/')>=4 else None
            if c is None: continue
            c['action']=a; c['name']=n; c['shard']=k
            if a=='fail':
                t=''.join(outs[n])
                det=re.search(r':438: [^\n]*?read \S+: (.*)', t); out=re.search(r':455: [^\n]*?read \S+: (.*)', t)
                c['detail']=det[1] if det else ''; c['outcome']=out[1] if out else ''
            cells.append(c)
def category(c):
    o=c['outcome']; d=c['detail']
    m=re.match(r'version \d+, "(.*)"$', d)
    stored=unq(m[1]) if m else None
    m2=re.search(r'the tree read writes as "(.*)"$', o)
    readback=unq(m2[1]) if m2 else None
    texts=[x for x in (stored,readback) if x]
    if 'want 2 (text, footnote_reference)' in o or 'footnote_reference' in o and 'holds 1 children' in o: return 'footnote-block-range'
    E=ew.get(c['input'],set()); C=cw.get(c['input'],set())
    differs = E!=C
    if differs and any(any(e in t for e in E) and not any(x in t for x in C) for t in texts): return 'earlier-writing-stored'
    if o.startswith('not observed'): return 'not-observed'
    if o.startswith('refused'): return 'refused'
    return 'other'
