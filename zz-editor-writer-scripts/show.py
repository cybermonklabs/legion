import sys,json
sys.path.insert(0,sys.argv[1])
from judge import *
only=sys.argv[3:] 
for r in map(json.loads,open(sys.argv[2])):
    if only and not any(r["id"].startswith(o) for o in only): continue
    j=judge(r)
    pm=r.get("pm")
    # for page-made documents, compare the four readings with each other
    if j is None or not r["md"]:
        v={"e(e)":same(r.get("wback"),r.get("gwback")),"g(e)":same(r.get("wback"),r.get("gew")),"e(g)":same(r.get("wback"),r.get("ggw"))}
        tag="NOT-STORED "+str(r.get("gwriteerr"))[:90] if r["md"] else "TREE"
        bad={k:x for k,x in v.items() if x!="same"}
    else:
        tag=""
        bad={k.replace("editor","E").replace("text, read by","<-"):x for k,x in j.items() if x!="same"}
    print(("BAD " if bad else "ok  ")+r["id"],tag,bad or "")
    print("   md",json.dumps(r["md"],ensure_ascii=False)); print("    w",json.dumps(r.get("w"),ensure_ascii=False),r.get("err") or ""); print("   gw",json.dumps(r.get("gw"),ensure_ascii=False),r.get("gwerr") or "")
