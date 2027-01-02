import sys,json
sys.path.insert(0,sys.argv[1])
import judge
def brief(n):
    if n is None: return None
    a={k:v for k,v in (n.get("attrs") or {}).items() if k in("spread","checked","href","src","link","title","label","level","alt","order") and v not in(None,)}
    s=n["type"]+(str(a) if a else "")
    if "text" in n: s="T"+json.dumps(n["text"])
    m=[ (x["type"]+str({k:v for k,v in x.get("attrs",{}).items() if v is not None and k in("href","title")})) for x in n.get("marks") or []]
    if m: s+="<"+",".join(m)+">"
    c=[brief(x) for x in n.get("content") or []]
    return s+("["+" ".join(c)+"]" if c else "")
show_all=len(sys.argv)>3 and sys.argv[3]=="all"
for l in open(sys.argv[2]):
    r=json.loads(l)
    v=judge.same(r.get("g"),r.get("pm"))
    if v=="same" and not show_all: continue
    print(v,r["id"],json.dumps(r["md"]))
    if r.get("g"): print("   G ",brief(judge.norm(r["g"])))
    else: print("   G refused:",r.get("gwriteerr"))
    if v!="same":
        print("   E ",brief(judge.norm(r["pm"])) if r.get("pm") else r.get("err"))
