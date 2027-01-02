"""cover2.py searches-per-row groups clones shared differ [slow-percent]: exactly slow-percent (10) slower everywhere; how often each way says "at most 10 %" (5 % is right at 10), one at a time and eight at a time with fixed groups (the group is the unit there).
draws: units drawn with repeats within rows (whole groups at eight), 95 % point. equal: measured + 1.645 x spread of these. A: each row's gap taken out, units swapped, 95 % point added to the measured gap. B: the limit itself tested: each row shifted so that the whole is exactly at the limit, units swapped, share of draws as small as the measured one <= 5 %."""
import sys,os,collections; sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import verdict as V, verdict_try as T, numpy as np, tempfile
k,G,M=map(int,sys.argv[1:4]); shared,differ=map(float,sys.argv[4:6]); slow=float(sys.argv[6]) if len(sys.argv)>6 else 10.; c=collections.Counter(); N=2000; lim=np.log(1.1)
for m in range(int(os.environ.get('OFFSET','0')),int(os.environ.get('OFFSET','0'))+M):
    rows=T.made(90000+m,n=(k,)*5,eff=[1+slow/100]*5,rounds=(4,4,3,4),failed=0,differ=differ,shared=shared,fixed=G)
    with tempfile.NamedTemporaryFile("w",suffix=".csv",delete=False) as f: f.write("\n".join(",".join(map(str,r)) for r in rows))
    runs=V.load(f.name); os.unlink(f.name); got,_,_,facts,_=V.pairs(runs,15000,{},frozenset()); g=np.random.default_rng(m); ok={}
    for w in V.WAYS:
        kept={n:[x for x in q if x[2] or x[3]] for n,q in got[w].items()}; ns=sorted(n for n in kept if kept[n]); rr=np.array([facts[n][0] for n in ns]); p=[kept[n] for n in ns]
        v=np.array([np.median([np.log(y/x) for x,y,_,_ in q]) for q in p]); a=np.array([np.median([x[0] for x in q]) for q in p]); b=np.array([np.median([x[1] for x in q]) for q in p])
        names=sorted(set(rr)); parts=[np.flatnonzero(rr==r) for r in names]; each=np.array([V.both(v[i],a[i],b[i]) for i in parts]); own=each.mean(0); unit=(np.array(ns)-1)%G if w[1]==8 else np.arange(len(ns)); U=unit.max()+1
        if w[1]==1: j=np.concatenate([i[g.integers(0,len(i),(N,len(i)))] for i in parts],1); d=V.five(v[j],a[j],b[j],np.concatenate([rr[i] for i in parts]),"mean")
        else:
            members=[np.flatnonzero(unit==u) for u in range(U)]; d=[]
            for pick in g.integers(0,U,(N//4,U)): j=np.concatenate([members[u] for u in pick]); d.append(V.five(v[j],a[j],b[j],rr[j],"mean") if len(set(rr[j]))==5 else own)
            d=np.array(d)
        up=np.quantile(d,.95,0); eq=own+1.645*d.std(0); flip=(g.random((N,U))<.5)[:,unit]; at=np.searchsorted(names,rr)
        for q,name in enumerate(("middle","slowest tenth")):
            res={"draws":up[q]<=lim,"equal":eq[q]<=lim}
            for way,shift in (("A",each[:,q]),("B",lim+each[:,q]-own[q])):
                s=shift[at]; v2=v-s; b2=b*np.exp(-s); t=V.five(np.where(flip,-v2,v2),np.where(flip,b2,a),np.where(flip,a,b2),rr,"mean")[:,q]; seen=V.five(v2,a,b2,rr,"mean")[q]
                res[way]=own[q]+np.quantile(t,.95)<=lim if way=="A" else ((t<=seen+1e-12).sum()+1)/(N+1)<=.05
            for way,x in res.items(): c[name,V.name(w),way]+=bool(x); ok[way]=ok.get(way,True) and bool(x)
    for way,x in ok.items(): c["all eight limits","",way]+=x
print(f"{5*k} searches, {G} groups, shared {shared:.0%}, lasting {differ:.0%}, {slow:g} % slower, {M} clones: says at most 10 %")
for x in sorted({x[:2] for x in c}): print("  ","%-16s %-21s"%x,"  ".join(f"{way} {c[(*x,way)]/M:6.1%}" for way in ("draws","equal","A","B")),flush=True)
