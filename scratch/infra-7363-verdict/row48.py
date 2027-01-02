"""row48.py clones: how often the 25 % limit for the middle of a single row is called "holds", when the form is exactly 25 % slower in that row. Row 2 (1 hour to 1 day) with 24 searches a batch beside 48, two batches at 4 %, then three or four at 1 %. Measured noise, rounds 4/4/3/4; one at a time single searches swap, eight at a time whole groups of about 16."""
import sys,os,json,collections; sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import verdict as V, numpy as np
M=int(sys.argv[1]); N=2000; REAL=json.load(open(os.environ['NOISE'])); WAYS=[(True,1),(True,8),(False,1),(False,8)]; SD=(.22,.23,.125,.23); R=(4,4,3,4); lim=np.log(1.25); K=192; place=np.arange(K)
c=collections.Counter()
for m in range(M):
    g=np.random.default_rng(57*m+11); own=g.normal(0,.03,K); like=g.integers(0,200,K)
    for w,((cold,tog),sd,n) in enumerate(zip(WAYS,SD,R)):
        pool=REAL[f"{str(cold).lower()}/{tog}"]; z=np.empty((2,K,n))
        for q,who in enumerate(like%len(pool)): p=np.array(pool[who])[g.choice(len(pool[who]),n,replace=len(pool[who])<n)]; z[:,q]=p.T[::1 if g.random()<.5 else -1]
        for k in (24,48):
            group=place//k*17+place%k%17; z2=z+(g.normal(0,sd/2**.5*.06**.5,(2,group.max()+1,n))[:,group] if tog==8 else 0)
            v=np.median(z2[1]-z2[0]+own[:,None]+lim,1); out=[]
            for upto in (2,3,4):
                i=np.flatnonzero(place<upto*k); unit=group[i] if tog==8 else np.arange(len(i)); f=(g.random((N,unit.max()+1))<.5)[:,unit]; x=v[i]-lim; t=V.middle(np.where(f,-x,x)); out.append(((t<=V.middle(x[None])[0]+1e-12).sum()+1)/(N+1))
            for name,hit in (("first, 4 %",out[0]<=.04),("+1 batch, 1 %",out[1]<=.01),("+2 batches, 1 %",out[2]<=.01),("4 % then 1 % (+1)",out[0]<=.04 or out[1]<=.01),("4 % then 1 % (+2)",out[0]<=.04 or out[2]<=.01)): c[k,w,name]+=hit
names=("cold alone","cold eight","warm alone","warm eight")
print(f"{M} clones; the row is exactly 25 % slower; share called 'holds'")
for k in (24,48):
    for w in range(4): print(f"  {k} a batch, {names[w]}".ljust(28)," ".join(f"{n}: {c[k,w,n]/M:5.1%}" for n in ("first, 4 %","+1 batch, 1 %","+2 batches, 1 %","4 % then 1 % (+1)","4 % then 1 % (+2)")))
