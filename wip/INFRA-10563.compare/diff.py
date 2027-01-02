import json,sys,re
def clean(n,drop=("blockId",)):
    a={k:v for k,v in (n.get("attrs") or {}).items() if v is not None and k not in drop}
    r={"type":n["type"]}
    if "text" in n: r["text"]=n["text"]
    if a: r["attrs"]=a
    if n.get("marks"): r["marks"]=n["marks"]
    if n.get("content"): r["content"]=[clean(c,drop) for c in n["content"]]
    return r
def first(a,b,at="doc"):
    if a==b: return
    for k in ("type","text","attrs","marks"):
        if a.get(k)!=b.get(k): return f"{at}.{k}: editor {json.dumps(a.get(k))} | server {json.dumps(b.get(k))}"
    x,y=a.get("content",[]),b.get("content",[])
    for i,(c,d) in enumerate(zip(x,y)):
        r=first(c,d,f"{at}/{c['type']}[{i}]")
        if r: return r
    return f"{at}: {len(x)} children | {len(y)} children"
n=0
for l in open(sys.argv[1]):
    r=json.loads(l)
    if r["kind"]!=sys.argv[2] or not re.search(sys.argv[3],r["head"]["md"]): continue
    h=r["head"]; e=h["editor"]
    print(ascii(h["md"])[:110]); print("   ", "ERR "+e["err"][:200] if e.get("err") else first(clean(e["pm"]),clean(h["stored"]))[:400])
    n+=1
    if n>=int(sys.argv[4]): break
