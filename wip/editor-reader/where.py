import json,sys
sys.path.insert(0,'../probe/repair-probe')
from judge import norm,same
def nt(n):
    if isinstance(n,dict): return {k:nt(v) for k,v in n.items() if k!='title'}
    if isinstance(n,list): return [nt(x) for x in n]
    return n
def kids(n): return [c["type"]+("*" if (c.get("attrs") or {}).get("spread") else "") for c in n.get("content") or []]
def walk(a,b,path):
    sa,sb=(a.get("attrs") or {}).get("spread"),(b.get("attrs") or {}).get("spread")
    if sa!=sb: print("   G",sa,"E",sb," > ".join(path),"| kids",kids(a))
    for i,(x,y) in enumerate(zip(a.get("content") or [],b.get("content") or [])): walk(x,y,path+[f'{x["type"]}{"*" if (x.get("attrs") or {}).get("spread") else ""}#{i+1}/{len(a["content"])}'])
for l in open(sys.argv[1]):
    r=json.loads(l)
    if not r.get('g') or not r.get('pm'): continue
    if same(nt(r['g']),nt(r['pm']))!='same':
        print(r['id']); walk(nt(r['g']),nt(r['pm']),[])
