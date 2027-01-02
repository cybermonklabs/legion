import json,sys,collections
rows=[json.loads(l) for l in open(sys.argv[1])]; n=int(sys.argv[2]) if len(sys.argv)>2 else 25
by=collections.defaultdict(list)
for r in rows:
    hurt=r['k'].startswith('right'); 
    if not hurt and 'right' in r['k']: continue
    c,l,x,g,o=r['id'].split('/'); by[(0 if hurt else 1,r['k'],c,x)].append((l,g,o,r))
tot=collections.Counter(k[1] for k,v in by.items() for _ in v); print(tot)
for k,v in sorted(by.items(),key=lambda e:(e[0][0],-len(e[1])))[:n]:
    r=min((e[3] for e in v),key=lambda r:len(r['t'])); print(len(v),*k[1:],sorted({e[0] for e in v}),json.dumps(r['t']),'| A',json.dumps(r['wa']),'| B',json.dumps(r['wb']) if r['wb']!=r['wa'] else '=')
