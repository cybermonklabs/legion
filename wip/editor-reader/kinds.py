# kinds.py <head rows> <base rows> : the reading counts of both sides, asks that Dispatch refuses counted by themselves
import json,sys,collections
sys.path.insert(0,'x')
from judge import same
def refused_ask(n):
    if n["type"]=="ask":
        k=n.get("content") or []
        t=[c["type"] for c in k]
        last=bool(t) and t[-1]=="bullet_list"
        body=t[:-1] if last else t
        if not body or any(x!="paragraph" for x in body): return True
        if last and all(not c.get("content") for c in k[:-1]): return True
        return False
    return any(refused_ask(c) for c in n.get("content") or [])
import gzip
def rows(p): return map(json.loads,(gzip.open if p.endswith('.gz') else open)(p,'rt'))
if __name__=="__main__":
    left=[]
    for p in sys.argv[1:]:
        c=collections.Counter()
        for r in rows(p):
            c["texts"]+=1
            if not r.get("g"): c["refused by pmdoc"]+=1; continue
            if refused_ask(r["g"]): c["refused for an ask"]+=1; k="refused ask, "
            else: c["stored"]+=1; k=""
            s=same(r["g"],r["pm"]) if r.get("pm") else "none"
            if s!="same":
                c[k+"read: "+s]+=1
                if p==sys.argv[1] and not k: left.append((r["id"],s,r["md"]))
        print(p,dict(c))
    for i,s,m in left: print(s,i,json.dumps(m)[:260])
