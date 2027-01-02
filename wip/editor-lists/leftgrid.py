import json,sys,collections
rows=[json.loads(l) for l in open(sys.argv[1])]
n=int(sys.argv[2]) if len(sys.argv)>2 else 30
w=[r for r in rows if not r['ok']]
print(len(rows),'rows',len(w),'wrong')
by=collections.defaultdict(list)
for r in w:
    a,b,c,g=r['id'].split('/'); by[c,g].append((a,b))
for k,v in sorted(by.items(),key=lambda x:-len(x[1]))[:n]:
    print(len(v),*k,'| lists',dict(collections.Counter(b for a,b in v).most_common(7)),'| wraps',dict(collections.Counter(a for a,b in v).most_common(6)))
