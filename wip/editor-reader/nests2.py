# nests2.py <seed> <count> <out> : small random nests with a definition, of every container and every leaf that the spacing rule tells apart
import json,random,sys
seed,n,out=int(sys.argv[1]),int(sys.argv[2]),sys.argv[3]; R=random.Random(seed)
LEAF=["a","a","# h","***","```\nc\n```","| t |\n| - |","h\\\ni\n===","### h"]
def ind(s,a,b): 
    l=s.split("\n"); return "\n".join((a if i==0 else (b if x.strip() else b.rstrip()))+x for i,x in enumerate(l))
k=0
def node(d):
    global k
    x=R.random()
    if x<.25 or d==0: return R.choice(["[x]: /u","[y]: /v"]) if R.random()<.45 else R.choice(LEAF)
    if x<.7:
        m=R.choice(["- ","- ","* ","1. ","2. "]); c=R.choice([1,1,1,2,2,3])
        return R.choice(["\n","\n","\n\n"]).join(ind(seq(d-1),m,"   " if m[0] in "12" else "  ") if R.random()>.06 else m.strip() for _ in range(c))
    if x<.84: return ind(seq(d-1),"> ","> ")
    k+=1
    if x<.92: return ind(seq(d-1),f"[^{k}]: ","    ")
    return ':::callout{#c%d kind="note" title="N"}\n%s\n:::'%(k,seq(d-1)) if R.random()<.8 else ':::callout{#c%d kind="note" title="N"}\n:::'%k
def seq(d):
    c=R.choice([1,1,2,2,3]); return "".join((R.choice(["\n","\n\n","\n\n"]) if i else "")+node(d) for i in range(c))
seen=set()
with open(out,"w") as f:
    while len(seen)<n:
        k=0; t=seq(3)
        if "]: /" not in t or len(t)>110 or not any(m in t for m in("- ","* ","1. ","2. ")) or t in seen: continue
        if R.random()<.5: t+="\n\n[x]"
        seen.add(t); f.write(json.dumps({"id":f"n{seed}.{len(seen)}","md":t})+"\n")
