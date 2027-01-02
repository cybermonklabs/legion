import json,sys,collections
other={'code','quote','rule','table','callout','note'}
rows=[json.loads(l) for l in open(sys.argv[1])]
w=[r for r in rows if not r['ok'] and r['id'].split('/')[1] not in other and r['id'].split('/')[2]!='emptyCallout']
print(len(w),'wrong of this class'); by=collections.defaultdict(list)
for r in w:
    a,b,c,g=r['id'].split('/'); by[a,c].append((b,g,r))
for k,v in sorted(by.items(),key=lambda x:-len(x[1]))[:int(sys.argv[2])]:
    r=min((x[2] for x in v),key=lambda r:len(r['t'])); print(len(v),*k,sorted({x[0] for x in v})[:8],json.dumps(r['t']),'->',json.dumps(r['w']))
