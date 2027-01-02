import json,sys,copy,re,collections
sys.path.insert(0,"/legion/scratch/tmp/rev3/probe/repair-probe")
from judge import same
def without(n,keys,title=False):
    n=copy.deepcopy(n)
    def go(x):
        if isinstance(x,dict):
            for k in keys: x.pop(k,None)
            if title:
                for k in("title","linkTitle"):
                    if isinstance(x.get(k),str): x[k]=re.sub(r"\n[ \t]+","\n",x[k])
            for v in x.values(): go(v)
        elif isinstance(x,list): [go(v) for v in x]
    go(n); return n
c=collections.Counter(); odd=[]; total=stored=0
for s in("k1","i1","i2","c13","g3","hand"):
    for r in map(json.loads,open(f"/legion/scratch/tmp/rev3/{s}.head")):
        total+=1
        if not r.get("g"): continue
        stored+=1; g,p=r["g"],r.get("pm"); k=same(g,p)
        if k=="same": continue
        if k=="spread": c[s,"spacing"]+=1; continue
        if p and same(without(g,[],True),without(p,[],True))!="diff": c[s,"title of cause 29"]+=1; continue
        if p and same(without(g,["checked"]),without(p,["checked"]))!="diff": c[s,"checkbox"]+=1; continue
        c[s,"other"]+=1; odd.append((s,r["id"],r["md"]))
print(total,stored,sum(c.values()))
for k,v in sorted(c.items()): print(k,v)
for o in sorted(odd,key=lambda o:len(o[2]))[:25]: print(o[0],o[1],json.dumps(o[2])[:200])
