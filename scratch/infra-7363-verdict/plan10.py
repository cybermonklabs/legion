"""plan10.py clones case...: how the searches are split over the five rows, when the rows weigh by their part of the real searches. SPLIT: searches of each row in one batch. Plan: two batches at 4 %, then one or two more at 1 %; the rest as in plan9.py, on the same made-up clones for every split."""
import sys,os,collections,json; sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import verdict as V, numpy as np
SHARE=np.array([4257,1135,4921,7889,7262.]); SHARE/=SHARE.sum(); W={"share":SHARE}
SPLIT={"48 each":(48,)*5,"by weight, 240":(36,24,48,72,60),"by weight, 264":(48,24,48,72,72)}
Z=(0,)*5; L=lambda up,down:tuple(np.array([down]*3+[up]*2,float)-SHARE@np.array([down]*3+[up]*2,float))
CASES={"10 everywhere":((10,)*4,Z),"10 by share, long look back slower":((10,)*4,L(10,0)),"10 by share, short look back slower":((10,)*4,L(0,10)),"equal":((0,)*4,Z),"3":((3,)*4,Z),"5":((5,)*4,Z),"expected":((6,2,2.5,2),Z),"10 cold alone only":((10,0,0,0),Z),"10 cold eight only":((0,10,0,0),Z),
 "20 in the rows over 7 days only":((0,)*4,(0,0,0,18.232,18.232)),"20 in the rows up to 7 days only":((0,)*4,(18.232,)*3+(0,0))}
M=int(sys.argv[1]); N=2000; REAL=json.load(open(os.environ['NOISE'])); WAYS=[(True,1),(True,8),(False,1),(False,8)]; shared=.06; differ=.03; OFF=int(os.environ.get("OFFSET","0"))
BASE=np.array([385,3818,1626,1216,674.]); WIDE=np.array([1.46,1.07,1.08,.89,.77]); SD=(.22,.23,.125,.23); K=288; R=(4,4,3,4); row=np.repeat(np.arange(5),K); place=np.tile(np.arange(K),5);
PLAN={}
for name,n in SPLIT.items():
    batch=place//np.array(n)[row]; G=max(1,round((sum(n)+25)/16)); group=np.zeros(5*K,int)
    for h in range(4): q=np.flatnonzero(batch==h); group[q]=np.arange(len(q))%G+h*G
    PLAN[name]=(batch,group)
def judge(v,a,b,r_,unit,g):
    """weights, measure -> (share for "at most 10 % slower", share for the other side); rows -> the same for the 25 %."""
    flip=(g.random((N,unit.max()+1))<.5)[:,unit]; lim=np.log(1.1); t=np.empty((2,5,N)); seen=np.empty((2,5)); y,n=0.,1.
    for r in range(5):
        i=np.flatnonzero(r_==r); f=flip[:,i]; v2=v[i]-lim; b2=b[i]*np.exp(-lim)
        t[0,r]=V.middle(np.where(f,-v2,v2)); seen[0,r]=V.middle(v2[None])[0]; t[1,r]=V.slowest(np.where(f,b2,a[i]),np.where(f,a[i],b2)); seen[1,r]=V.slowest(a[i][None],b2[None])[0]
        own=seen[0,r]+lim
        if own>np.log(1.08): l2=np.log(1.25); x=V.middle(np.where(f,-(v[i]-l2),v[i]-l2)); s=own-l2; y=max(y,((x<=s+1e-12).sum()+1)/(N+1)); n=min(n,((x>=s-1e-12).sum()+1)/(N+1))
    out={"rows":(y,n)}
    for name,w in W.items():
        for q in (0,1): T,s=w@t[q],w@seen[q]; out[name,q]=(((T<=s+1e-12).sum()+1)/(N+1),((T>=s-1e-12).sum()+1)/(N+1))
    return out
NAMES=("cold alone","cold eight","warm alone","warm eight")
for case in sys.argv[2:] or CASES:
    slow4,rows5=CASES[case]; c=collections.Counter(); more=np.array(rows5)[row]/100
    for m in range(OFF,OFF+M):
        g=np.random.default_rng(91*m+3); t=BASE[row]*np.exp(g.normal(0,1,5*K)*WIDE[row])
        while (t>15000).any(): i=t>15000; t[i]=BASE[row[i]]*np.exp(g.normal(0,1,i.sum())*WIDE[row[i]])
        own=g.normal(0,differ,5*K); like=g.integers(0,200,5*K); looks={p:[[],[],[]] for p in PLAN}
        for (cold,tog),sd,slow,n in zip(WAYS,SD,slow4,R):
            pool=REAL[f"{str(cold).lower()}/{tog}"]; z=np.empty((2,5*K,n)); part=shared if tog==8 else 0.
            for q,who in enumerate(like%len(pool)): p=np.array(pool[who])[g.choice(len(pool[who]),n,replace=len(pool[who])<n)]; z[:,q]=p.T[::1 if g.random()<.5 else -1]
            for p,(batch,group) in PLAN.items():
                z2=z+(g.normal(0,sd/2**.5*part**.5,(2,group.max()+1,n))[:,group] if part else 0)
                x=np.log(t)[:,None]+z2[0]; y=np.log(t)[:,None]+own[:,None]+np.log(1+slow/100)+more[:,None]+z2[1]; v,a,b=np.median(y-x,1),np.exp(np.median(x,1)),np.exp(np.median(y,1))
                for h,upto in enumerate((2,3,4)): q=batch<upto; looks[p][h].append(judge(v[q],a[q],b[q],row[q],group[q] if tog==8 else np.arange(q.sum()),g))
        for p in PLAN:
            for w,name in enumerate(NAMES):
                for q in (0,1): s_=[looks[p][h][w]["share",q][0] for h in (0,1,2)]; hit=(s_[0]<=.05,s_[0]<=.04,s_[1]<=.01,s_[2]<=.01,s_[0]<=.04 or s_[1]<=.01,s_[0]<=.04 or s_[2]<=.01); c.update({(p,name,q,i):int(x) for i,x in enumerate(hit)})
            def verdict(h,l):
                all_=[j["share",q] for j in looks[p][h] for q in (0,1)]+[j["rows"] for j in looks[p][h]]; return "passed" if all(y<=l for y,_ in all_) else "not" if any(n<=l for _,n in all_) else "open"
            one,first,small,large=verdict(0,.05),verdict(0,.04),verdict(1,.01),verdict(2,.01)
            for name,o in (("one",one),("first",first),("+240",small if first=="open" else first),("+480",large if first=="open" else first)): c[p,name,o]+=1
    print(f"CASE {case}, {M} clones from {OFF}, by share {100*(np.exp(SHARE@np.array(rows5)/100)-1):.1f} over the ways' own")
    for how in PLAN: print(f"   {how} VERDICT".ljust(34)," | ".join(f"{n}: passed {c[how,n,'passed']/M:6.1%} not {c[how,n,'not']/M:6.1%}" for n in ("one","first","+240","+480")))
    for name in NAMES:
        for q in (0,1):
            for how in PLAN: print(f"   {how} {name} {('middle','slowest tenth')[q]}".ljust(34)," ".join(f"{x} {c[how,name,q,i]/M:6.1%}" for i,x in enumerate(("480 at 5","480 at 4","720 at 1","960 at 1","4 then 1 (720)","4 then 1 (960)"))),flush=True)
