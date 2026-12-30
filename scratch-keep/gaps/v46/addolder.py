import json
G='/legion/scratch/tmp/core62/gaps/'; p=G+'v46/builds.py'; t=open(p).read()
a="json.dump(B,open(G+'v46/builds.json','w'),indent=1)"; assert t.count(a)==1
t=t.replace(a,'''sys.path.insert(0,G+'v46'); import older_builds as O
new={b['id'] for b in B}; O.add(b,R,M,I); renewed={b['id'] for b in B}-new
old=json.load(open('/legion/scratch/tmp/core62/builds-now40.json')); again=json.load(open(G+'v39/builds-again.json')); ids={b['id'] for b in old}
old+=[b for b in again if b['id'] not in ids]; mine=('inbox.go','mailbox.go','mailcore.go')
for x in old:
    files={e['file'].split('/')[-1] for e in x['edits']}
    if not files & set(mine): continue
    for f in files: src.setdefault(f,open(K+f).read())
    stands=all(src[e['file'].split('/')[-1]].count(e['old'])==1 for e in x['edits'])
    if x['id'] in renewed: continue
    if stands: B.append(x)
    elif x['id'] not in O.SAME and x['id'] not in O.GONE: print('NO ANSWER YET:',x['id'],x['case'],[(e['old'][:120],e['new'][:120]) for e in x['edits']])
assert all(s in {b['id'] for b in B} for s,_ in O.SAME.values())
'''+a)
open(p,'w').write(t)
p=G+'v46/sum.py'; t=open(p).read(); assert t.count('(rec-\\d+)')==1; t=t.replace('(rec-\\d+)','([\\w.-]+)'); open(p,'w').write(t)
