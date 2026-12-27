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
i=0; rows=[]; un=collections.Counter()
while i<len(raw):
    n,i=vi(raw,i); e=raw[i:i+n]; i+=n
    for f,v in fields(e):
        if f==7 and isinstance(v,bytes):
            d={}; m={}
            for g,x in fields(v):
                if g in(7,8,11) and isinstance(x,bytes): d[g]=x.decode("utf8","replace")
                pass
                if g==18:
                    for h,y in fields(x):
                        if isinstance(y,bytes): m[h]=dur(y)
                        else: m[h]=y
            un[d.get(11)]+=1; rows.append((d.get(8),d.get(11),d.get(7),0,m))
print(len(rows),un.most_common()); loc=[r for r in rows if r[1] not in("remote cache hit","disk cache hit",None)]
print("metric fields",collections.Counter(k for r in loc for k in r[4]).most_common(20)); print(loc[0] if loc else None)
import pickle; pickle.dump(loc,open("loc.pkl","wb"))
by=collections.defaultdict(lambda:[0,0.0,0.0])
for r in loc: b=by[r[0]]; b[0]+=1; b[1]+=r[4].get(8,0); b[2]+=r[4].get(1,0)
for k,v in sorted(by.items(),key=lambda x:-x[1][1])[:12]: print("%-24s n=%d exec=%.0fs total=%.0fs"%(k,*v))
for r in sorted(loc,key=lambda r:-r[4].get(8,0))[:16]: print("%6.0fs exec %6.0fs total %s %s"%(r[4].get(8,0),r[4].get(1,0),r[0],r[2]))
t0=min(r[4][20] for r in loc if 20 in r[4]); end=max(r[4][20]+r[4].get(8,0) for r in loc if 20 in r[4])
print("local span %.0fs"%(end-t0)); big=sorted(loc,key=lambda r:-r[4].get(8,0))[:12]
for r in sorted(big,key=lambda r:r[4].get(20,0)): print("  +%5.0fs for %5.0fs %s %s"%(r[4].get(20,0)-t0,r[4].get(8,0),r[0],r[2]))
ev=sorted([(r[4][20],1) for r in loc if 20 in r[4]]+[(r[4][20]+r[4].get(8,0),-1) for r in loc if 20 in r[4]]); c=0; last=None; hist=collections.Counter()
for t,d in ev:
    if last is not None: hist[min(c,6)]+=t-last
    c+=d; last=t
print("seconds with N local steps running",{k:round(v) for k,v in sorted(hist.items())})
