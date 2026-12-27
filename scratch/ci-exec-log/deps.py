import sys,subprocess,collections,datetime
raw=subprocess.run(["zstd","-dc",sys.argv[1]],capture_output=True).stdout if subprocess.run("command -v zstd",shell=True,capture_output=True).returncode==0 else None
if raw is None:
    import zstandard,io; raw=zstandard.ZstdDecompressor().stream_reader(open(sys.argv[1],"rb")).read()
def vi(b,i):
    n=s=0
    while True:
        c=b[i]; i+=1; n|=(c&127)<<s; s+=7
        if c<128: return n,i
def fields(b):
    i=0
    while i<len(b):
        k,i=vi(b,i); f,w=k>>3,k&7
        if w==0: v,i=vi(b,i)
        elif w==2: n,i=vi(b,i); v=b[i:i+n]; i+=n
        elif w==1: v=b[i:i+8]; i+=8
        elif w==5: v=b[i:i+4]; i+=4
        else: raise ValueError(w)
        yield f,v
def dur(b):
    s=n=0
    for f,v in fields(b):
        if f==1: s=v
        if f==2: n=v
    return s+n/1e9

def packed(v):
    o=[];i=0
    while i<len(v): n,i=vi(v,i); o.append(n)
    return o
kinds=collections.Counter(); sets={}; spawns=[]; shape=collections.Counter()
i=0
while i<len(raw):
    n,i=vi(raw,i); e=raw[i:i+n]; i+=n
    eid=None; body=None
    for f,v in fields(e):
        if f==1 and not isinstance(v,bytes): eid=v
        elif isinstance(v,bytes): body=(f,v)
    if not body: continue
    kinds[body[0]]+=1
    if body[0]==7:
        d={"out":[]}
        for g,x in fields(body[1]):
            if g in (7,8,11): d[g]=x.decode("utf8","replace")
            elif g in (4,5): d[g]=x
            elif g==6:
                for h,y in fields(x):
                    shape[("out",h,type(y).__name__)]+=1
                    if not isinstance(y,bytes): d["out"].append(y)
            elif g==18:
                for h,y in fields(x):
                    if isinstance(y,bytes): d["m%d"%h]=dur(y)
        spawns.append(d)
    elif body[0]==6:
        direct=[];trans=[]
        for g,x in fields(body[1]):
            shape[("set",g,type(x).__name__)]+=1
            if isinstance(x,bytes): (trans if g==4 else direct).extend(packed(x))
            else: (trans if g==4 else direct).append(x)
        sets[eid]=(direct,trans)
print(kinds,shape.most_common(12))
loc=[s for s in spawns if s.get(11)=="linux-sandbox" and "m20" in s]
loc.sort(key=lambda s:s["m20"])
import functools
sys.setrecursionlimit(100000)
def has(root,want):
    seen=set(); st=[root]
    while st:
        r=st.pop()
        if r in seen or r is None: continue
        seen.add(r); d,t=sets.get(r,((),()))
        if want.intersection(d): return True
        st.extend(t)
    return False
res=collections.Counter(); ex=[]; secs=collections.Counter()
for k,b in enumerate(loc):
    t=b["m20"]
    ended=[a for a in loc if a is not b and abs(a["m20"]+a.get("m8",0)-t)<0.25 and a["m20"]<t]
    if not ended: res["no step had just ended"]+=1; continue
    needs=[a for a in ended if a["out"] and (has(b.get(4),set(a["out"])) or has(b.get(5),set(a["out"])))]
    if needs: res["needed the step that had just ended"]+=1
    else:
        res["did NOT need it"]+=1; a=max(ended,key=lambda a:a.get("m8",0)); ex.append((a.get("m8",0),a[8],a[7],b[8],b[7])); secs[a[8]]+=a.get("m8",0)
print(len(loc),dict(res)); print("ran before an unrelated step, by kind (s)",{k:round(v) for k,v in secs.most_common(6)})
for x in sorted(ex,reverse=True)[:10]: print("%5.0fs %s %s -> %s %s"%x)
