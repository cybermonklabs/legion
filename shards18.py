import json,os,sys
specs=set(open(os.environ["TMPDIR"]+"/ow/h18specs.txt").read().split())
g={}
exec(open("browser-groups.bzl").read(),g)
real=g["BROWSER_REAL_GROUPS"]; stub=g["BROWSER_STUB_GROUPS"]; split=g["BROWSER_SPLIT_SPECS"]
def jh(s):
    h=0
    for c in s.encode("utf-16-be")[0:]: pass
    for c in s: h=(31*h+ord(c))&0xffffffff
    return h-(1<<32) if h&(1<<31) else h
out=set()
for s in specs:
    if s in split: out|=set(split[s]["shards"]); continue
    st=s.endswith(".stub.e2e.ts"); gs=stub if st else real; base=3001 if st else 1001
    i=next((k for k,x in enumerate(gs) if s in x["specs"]),None)
    if i is None:
        if s=="e2e/block-state.e2e.ts": i=len(real)
        else: i=jh(s)%len(gs)
    out.add(base+i); print(s,base+i,file=sys.stderr)
print("\n".join(f"//packages/dispatch:e2e_full_shard_{n}" for n in sorted(out)))
