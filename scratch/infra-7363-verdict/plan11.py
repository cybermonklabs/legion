"""plan11.py clones case...: the pairs after the run on the copy, with the newer shared code in both forms, judged by themselves with the run's rule in ONE look. How many searches, how many rounds, which level? SIZE: batches of 132 or 264 searches, split by weight. ROUNDS: cold alone, cold eight, warm alone, warm eight. The cases are the folded form's real loss, the same with the newer and with the measured code. "factor" is the other way: both codes in both forms on the same searches, the ratio of the two ratios at the upper end of its 95 % interval (searches redrawn within their row, 400 times) times the run's own result with 528 searches, once its middle value and once its upper end; it holds if every product is at most 1.10 and 1.25. Everything else as in plan10.py."""
import sys,os,collections,json; sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import verdict as V, numpy as np
SHARE=np.array([4257,1135,4921,7889,7262.]); SHARE/=SHARE.sum(); W={"share":SHARE}
SPLIT={"132":(24,12,24,36,36),"264":(48,24,48,72,72),"528":(96,48,96,144,144)}; TURNS={"4 4 3 4":(4,4,3,4),"3 3 3 3":(3,3,3,3),"2 2 2 2":(2,2,2,2)}
Z=(0,)*5; L=lambda up,down:tuple(np.array([down]*3+[up]*2,float)-SHARE@np.array([down]*3+[up]*2,float))
CASES={"10 everywhere":((10,)*4,Z),"10 by share, long look back slower":((10,)*4,L(10,0)),"10 by share, short look back slower":((10,)*4,L(0,10)),"equal":((0,)*4,Z),"7":((7,)*4,Z),"3":((3,)*4,Z),"5":((5,)*4,Z),"expected":((6,2,2.5,2),Z),"10 cold alone only":((10,0,0,0),Z),"10 cold eight only":((0,10,0,0),Z),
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
def parts(v,a,b,r_,idx):
    """ids -> logarithms: middle over the rows, slowest tenth over the rows, middle of each row"""
    mid=np.array([V.middle(v[i]) for i in idx]); slow=np.array([V.slowest(a[i],b[i]) for i in idx]); return np.vstack([SHARE@mid,SHARE@slow,mid])
def redraw(r_,g,n=400): return [(lambda i:i[g.integers(0,len(i),(n,len(i)))])(np.flatnonzero(r_==r)) for r in range(5)]
def own(r_): return [np.flatnonzero(r_==r)[None] for r in range(5)]
TOP=np.log([1.10,1.10]+[1.25]*5)
NAMES=("cold alone","cold eight","warm alone","warm eight"); LEVELS=(.05,.04,.025,.01)
for case in sys.argv[2:] or CASES:
    slow4,rows5=CASES[case]; c=collections.Counter(); more=np.array(rows5)[row]/100
    for m in range(OFF,OFF+M):
        g=np.random.default_rng(91*m+3); t=BASE[row]*np.exp(g.normal(0,1,5*K)*WIDE[row])
        while (t>15000).any(): i=t>15000; t[i]=BASE[row[i]]*np.exp(g.normal(0,1,i.sum())*WIDE[row[i]])
        own_=g.normal(0,differ,5*K); like=g.integers(0,200,5*K); got=collections.defaultdict(list)
        fac=collections.defaultdict(list)
        for w,((cold,tog),sd,slow) in enumerate(zip(WAYS,SD,slow4)):
            n=4; pool=REAL[f"{str(cold).lower()}/{tog}"]; z=np.empty((2,5*K,n)); part=shared if tog==8 else 0.
            for q,who in enumerate(like%len(pool)): p=np.array(pool[who])[g.choice(len(pool[who]),n,replace=len(pool[who])<n)]; z[:,q]=p.T[::1 if g.random()<.5 else -1]
            def arm(k,who=like):
                e=np.empty((2,5*K,k))
                for q,w_ in enumerate(who%len(pool)): p=np.array(pool[w_])[g.choice(len(pool[w_]),k,replace=len(pool[w_])<k)]; e[:,q]=p.T[::1 if g.random()<.5 else -1]
                x=np.log(t)[:,None]+e[0]; y=np.log(t)[:,None]+own_[:,None]+np.log(1+slow/100)+more[:,None]+e[1]; return np.median(y-x,1),np.exp(np.median(x,1)),np.exp(np.median(y,1))
            q=PLAN["528"][0]<1; ids=np.flatnonzero(q); pick=lambda z_:tuple(k[ids] for k in z_); run=pick(arm(R[w])); r1=row[ids]; mid=parts(*run,r1,own(r1))[:,0]; up=np.quantile(parts(*run,r1,redraw(r1,g)),.95,axis=1)
            for p in PLAN:
                sub=np.flatnonzero(PLAN[p][0]<1); r2=row[sub]; draw=redraw(r2,g)
                for how,turns in TURNS.items():
                    o,nw=(tuple(k[sub] for k in arm(turns[w])) for _ in (0,1)); f=np.quantile(parts(*nw,r2,draw)-parts(*o,r2,draw),.95,axis=1); fac[p,how].append(((mid+f<=TOP).all(),(up+f<=TOP).all()))
            for p,(batch,group) in PLAN.items():
                z2=z+(g.normal(0,sd/2**.5*part**.5,(2,group.max()+1,n))[:,group] if part else 0); q=batch<1
                for how,turns in TURNS.items():
                    k=turns[w]; x=np.log(t)[:,None]+z2[0,:,:k]; y=np.log(t)[:,None]+own_[:,None]+np.log(1+slow/100)+more[:,None]+z2[1,:,:k]; v,a,b=np.median(y-x,1),np.exp(np.median(x,1)),np.exp(np.median(y,1))
                    got[p,how].append(judge(v[q],a[q],b[q],row[q],group[q] if tog==8 else np.arange(q.sum()),g))
        for key,ways in got.items():
            all_=[j["share",q] for j in ways for q in (0,1)]+[j["rows"] for j in ways]
            for l in LEVELS: c[key,l,"passed" if all(y<=l for y,_ in all_) else "not" if any(n<=l for _,n in all_) else "open"]+=1
            for w,j in enumerate(ways):
                for q in (0,1): c[key,"single",w,q]+=j["share",q][0]<=.05
        for key,x in fac.items(): c[key,"fac",0]+=all(a for a,_ in x); c[key,"fac",1]+=all(b for _,b in x)
    print(f"CASE {case}, {M} clones from {OFF}")
    for (p,how) in got:
        print(f"   {p} searches, rounds {how}".ljust(36)," | ".join(f"{100*l:g}%: passed {c[(p,how),l,'passed']/M:6.1%} not {c[(p,how),l,'not']/M:6.1%}" for l in LEVELS),"| highest single measure at 5%%: %5.1f%%"%(100*max(c[(p,how),"single",w,q] for w in range(4) for q in (0,1))/M),f"| factor: times the middle {c[(p,how),'fac',0]/M:6.1%}, times the upper end {c[(p,how),'fac',1]/M:6.1%}",flush=True)
