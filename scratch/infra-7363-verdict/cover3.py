"""cover3.py clones case...: way B (each row also moved by what its own gap differs from the mean) beside way C (every row shortened by the same G), on the same clones and swaps: two batches of 240, rounds 4/4/3/4, measured noise, fixed groups at eight.
For each measure over the five rows: share of clones in which 10 % is ruled out, with one look at 240 (5 %), one look at 480 (5 %), and two looks (1 %, then 4 %). Then the whole verdict with two looks."""
import sys,os,collections,json; sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import verdict as V, numpy as np
Z=(0,0,0,0,0); D=(-6,-3,0,3,6)
CASES={"10 everywhere":((10,)*4,Z),"10 everywhere, rows 4 to 16":((10,)*4,D),"equal":((0,)*4,Z),"3":((3,)*4,Z),"5":((5,)*4,Z),"5, rows -1 to 11":((5,)*4,D),"expected":((6,2,2.5,2),Z),"expected, rows -6 to +6 around it":((6,2,2.5,2),D),"10 cold alone only":((10,0,0,0),Z),"10 cold eight only":((0,10,0,0),Z)}
M=int(sys.argv[1]); N=2000; REAL=json.load(open(os.environ['NOISE'])); WAYS=[(True,1),(True,8),(False,1),(False,8)]; shared=float(os.environ.get("SHARED",".06")); differ=float(os.environ.get("DIFFER",".03")); OFF=int(os.environ.get("OFFSET","0"))
BASE=np.array([385,3818,1626,1216,674.]); WIDE=np.array([1.46,1.07,1.08,.89,.77]); SD=(.22,.23,.125,.23); K=96; k=48; R=(4,4,3,4); row=np.repeat(np.arange(5),K); place=np.tile(np.arange(K),5); batch=place//k
G=max(1,round((5*k+25)/16)); group=np.zeros(5*K,int)
for h in (0,1): q=np.flatnonzero(batch==h); group[q]=np.arange(len(q))%G+h*G
def judge(v,a,b,r_,unit,g):
    at=[np.flatnonzero(r_==r) for r in range(5)]; own=np.array([V.both(v[i],a[i],b[i]) for i in at]); flip=(g.random((N,unit.max()+1))<.5)[:,unit]; lim=np.log(1.1); out={}
    for q in (0,1):
        for way in "BC":
            t=seen=0
            for r,i in enumerate(at):
                s=lim+(own[r,q]-own[:,q].mean() if way=="B" else 0); f=flip[:,i]; v2=v[i]-s; b2=b[i]*np.exp(-s)
                if q==0: t=t+V.middle(np.where(f,-v2,v2)); seen=seen+V.middle(v2[None])[0]
                else: t=t+V.slowest(np.where(f,b2,a[i]),np.where(f,a[i],b2)); seen=seen+V.slowest(a[i][None],b2[None])[0]
            out[way,q]=(((t<=seen+1e-12).sum()+1)/(N+1),((t>=seen-1e-12).sum()+1)/(N+1))
    y,n=0.,1.
    for r,i in enumerate(at):
        if own[r,0]>np.log(1.08): l2=np.log(1.25); f=flip[:,i]; t=V.middle(np.where(f,-(v[i]-l2),v[i]-l2)); s=own[r,0]-l2; y=max(y,((t<=s+1e-12).sum()+1)/(N+1)); n=min(n,((t>=s-1e-12).sum()+1)/(N+1))
    out["rows"]=(y,n); return out
NAMES=("cold alone","cold eight","warm alone","warm eight")
for case in sys.argv[2:] or CASES:
    slow4,rows5=CASES[case]; c=collections.Counter(); more=np.array(rows5)[row]/100
    for m in range(OFF,OFF+M):
        g=np.random.default_rng(77*m+5); t=BASE[row]*np.exp(g.normal(0,1,5*K)*WIDE[row])
        while (t>15000).any(): i=t>15000; t[i]=BASE[row[i]]*np.exp(g.normal(0,1,i.sum())*WIDE[row[i]])
        own=g.normal(0,differ,5*K); like=g.integers(0,200,5*K); looks=[[],[]]
        for (cold,tog),sd,slow,n in zip(WAYS,SD,slow4,R):
            pool=REAL[f"{str(cold).lower()}/{tog}"]; z=np.empty((2,5*K,n)); part=shared if tog==8 else 0.
            for q,who in enumerate(like%len(pool)): p=np.array(pool[who])[g.choice(len(pool[who]),n,replace=len(pool[who])<n)]; z[:,q]=p.T[::1 if g.random()<.5 else -1]
            z+=g.normal(0,sd/2**.5*part**.5,(2,2*G,n))[:,group]
            x=np.log(t)[:,None]+z[0]; y=np.log(t)[:,None]+own[:,None]+np.log(1+slow/100)+more[:,None]+z[1]; v,a,b=np.median(y-x,1),np.exp(np.median(x,1)),np.exp(np.median(y,1))
            for h in (0,1): p=batch<=h; looks[h].append(judge(v[p],a[p],b[p],row[p],group[p] if tog==8 else np.arange(p.sum()),g))
        for way in "BC":
            for w,name in enumerate(NAMES):
                for q in (0,1): p1,p2=(looks[h][w][way,q][0] for h in (0,1)); c[way,name,q,0]+=p1<=.05; c[way,name,q,1]+=p2<=.05; c[way,name,q,2]+=p1<=.01; c[way,name,q,3]+=p1<=.01 or p2<=.04
            for h,l in ((0,.01),(1,.04)):
                all_=[j[way,q] for j in looks[h] for q in (0,1)]+[j["rows"] for j in looks[h]]
                out="passed" if all(y<=l for y,_ in all_) else "not passed" if any(n<=l for _,n in all_) else "open"
                if out!="open": break
            c[way,out]+=1; c[way,"first"]+=h==0 and out=="passed"
    print(f"CASE {case}, {M} clones from {OFF}, shared {shared:.0%}, lasting {differ:.0%}")
    for way in "BC": print(f"   {way} verdict, two looks".ljust(34),"  ".join(f"{x} {c[way,x]/M:6.1%}" for x in ("passed","first","not passed","open")))
    for name in NAMES:
        for q in (0,1):
            for way in "BC": print(f"   {way} {name} {('middle','slowest tenth')[q]}".ljust(34),"  ".join(f"{x} {c[way,name,q,i]/M:6.1%}" for i,x in enumerate(("240 at 5","480 at 5","240 at 1","both looks"))),flush=True)
