"""plan3.py clones case...: which plan of searches and rounds shows "passed". Slowness in percent per way: cold alone, cold eight, warm alone, warm eight.
PLANS: name -> (searches per row in a batch, batches, rounds cold alone / cold eight / warm alone / warm eight, levels). Two levels = two looks: batch 1 at the first, if open all at the second. Hours per batch from the implementer's sums (240 searches: cold alone 1.51 a round, warm alone .23, eight .19 a pair of rounds: about half each), in proportion to the searches.
Limits tested by way B (units = searches, or whole fixed groups of 16 at eight). A row's 25 % is tested only where its middle is over 8 %. Lost answers are not in it."""
import sys,os,collections,json; sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import verdict as V, numpy as np
CASES={"equal":(0,0,0,0),"expected":(6,2,2.5,2),"3":(3,3,3,3),"5":(5,5,5,5),"10 in all":(10,)*4,"10 cold alone only":(10,0,0,0),"10 cold eight only":(0,10,0,0),"10 warm eight only":(0,0,0,10),"10 warm alone only":(0,0,10,0),"12 cold alone only":(12,0,0,0),"15 cold alone only":(15,0,0,0)}
M=int(sys.argv[1]); N=1000; REAL=json.load(open(os.environ['NOISE'])) if os.environ.get('NOISE') else None; WAYS=[(True,1),(True,8),(False,1),(False,8)]; shared=float(os.environ.get("SHARED",".06")); differ=float(os.environ.get("DIFFER",".03"))
BASE=np.array([385,3818,1626,1216,674.]); WIDE=np.array([1.46,1.07,1.08,.89,.77]); SD=(.22,.23,.125,.23); K=144; row=np.repeat(np.arange(5),K); place=np.tile(np.arange(K),5); OFF=int(os.environ.get("OFFSET","0"))
def judge(v,a,b,r_,unit,g,alpha):
    at=[np.flatnonzero(r_==r) for r in range(5)]; own=np.array([V.both(v[i],a[i],b[i]) for i in at]); U=unit.max()+1; flip=(g.random((N,U))<.5)[:,unit]; yes,no=True,False
    for q in (0,1):
        lim=np.log(1.1); s=lim+own[:,q]-own[:,q].mean(); t=0
        for r,i in enumerate(at):
            f=flip[:,i]; v2=v[i]-s[r]; b2=b[i]*np.exp(-s[r]); t=t+(V.middle(np.where(f,-v2,v2)) if q==0 else V.slowest(np.where(f,b2,a[i]),np.where(f,a[i],b2)))
        t=t/5; seen=own[:,q].mean()-lim; yes&=((t<=seen+1e-12).sum()+1)/(N+1)<=alpha; no|=((t>=seen-1e-12).sum()+1)/(N+1)<=alpha
    for r,i in enumerate(at):
        if own[r,0]>np.log(1.08):
            lim=np.log(1.25); f=flip[:,i]; t=V.middle(np.where(f,-(v[i]-lim),v[i]-lim)); seen=own[r,0]-lim; yes&=((t<=seen+1e-12).sum()+1)/(N+1)<=alpha; no|=((t>=seen-1e-12).sum()+1)/(N+1)<=alpha
    return yes,no
A,B=(4,4,3,4),(3,6,6,6); k=48
PLANS={"1 T 240+240, 1/4":(k,A,((48,.01),(96,.04))),"2 T 240+240+240, 1/2/2":(k,A,((48,.01),(96,.02),(144,.02))),"3 T 240+240+240, .5/2.5/2":(k,A,((48,.005),(96,.025),(144,.02))),"4 T 240+240+240, 1/3/1":(k,A,((48,.01),(96,.03),(144,.01))),
 "5 O 480, 5":(k,A,((96,.05),)),"6 O 480+240, 3/2":(k,A,((96,.03),(144,.02))),"7 O 480+240, 4/1":(k,A,((96,.04),(144,.01))),"8 O 480+240, 3/2, cold 3 rest 6":(k,B,((96,.03),(144,.02))),"9 T 240+240, 1/4, cold 3 rest 6":(k,B,((48,.01),(96,.04)))}
hours=lambda k,rr:k/48*(1.511*rr[0]+.233*rr[2]+.0945*(rr[1]+rr[3]))
for case in sys.argv[2:] or CASES:
    c=collections.Counter()
    for m in range(OFF,OFF+M):
        g=np.random.default_rng(31*m+7); t=BASE[row]*np.exp(g.normal(0,1,5*K)*WIDE[row])
        while (t>15000).any(): i=t>15000; t[i]=BASE[row[i]]*np.exp(g.normal(0,1,i.sum())*WIDE[row[i]])
        own=g.normal(0,differ,5*K); like=g.integers(0,200,5*K)
        for plan,(k,rounds,looks) in PLANS.items():
            batch=place//k; G=max(1,round((5*k+25)/16)); group=np.zeros(5*K,int)
            for h in range(batch.max()+1): q=np.flatnonzero(batch==h); group[q]=np.arange(len(q))%G+h*G
            data=[]
            for (cold,tog),sd,slow,n in zip(WAYS,SD,CASES[case],rounds):
                part=shared if tog==8 else 0.
                if REAL:
                    pool=REAL[f"{str(cold).lower()}/{tog}"]; z=np.empty((2,5*K,n))
                    for q,who in enumerate(like%len(pool)): p=np.array(pool[who])[g.choice(len(pool[who]),n,replace=len(pool[who])<n)]; z[:,q]=p.T[::1 if g.random()<.5 else -1]
                    z+=g.normal(0,sd/2**.5*part**.5,(2,group.max()+1,n))[:,group]
                else: z=g.normal(0,sd/2**.5*(1-part)**.5,(2,5*K,n))+g.normal(0,sd/2**.5*part**.5,(2,group.max()+1,n))[:,group]
                x=np.log(t)[:,None]+z[0]; y=np.log(t)[:,None]+own[:,None]+np.log(1+slow/100)+z[1]; data.append((np.median(y-x,1),np.exp(np.median(x,1)),np.exp(np.median(y,1))))
            for look,(upto,alpha) in enumerate(looks):
                pick=place<upto; res=[judge(v[pick],a[pick],b[pick],row[pick],group[pick] if tog==8 else np.arange(pick.sum()),g,alpha) for (cold,tog),(v,a,b) in zip(WAYS,data)]
                out="passed" if all(y for y,_ in res) else "not passed" if any(n for _,n in res) else "open"
                for later in range(look,len(looks)): c[plan,"by",later,out]+=out!="open"
                if out!="open": break
    print(f"CASE {case} {CASES[case]}, {'measured' if REAL else 'normal'} noise, {M} clones from {OFF}, shared {shared:.0%}, lasting {differ:.0%}")
    for plan,(k,rounds,looks) in PLANS.items(): print("   %-34s"%plan," | ".join(f"by {upto*5} searches ({upto/48*hours(48,rounds):.1f} h): passed {c[plan,'by',l,'passed']/M:6.1%} not {c[plan,'by',l,'not passed']/M:6.1%}" for l,(upto,_) in enumerate(looks)),flush=True)
