import numpy as np, sys
rng=np.random.default_rng(int(sys.argv[1]))
G=8;H=4;N=12;SH=1000;T=400
order=np.array([0]*4+[1]*4+[0]*4,bool)
idx=np.argsort(rng.random((SH,G,N)),axis=2)[:,:,:H]
# a noisy stretch covers one listener's turn in one Job: both sizes, 8 returns in a row
def values(q,size,add):
    v=np.where(rng.random((G,N))<.3, rng.gamma(2,.7,(G,N)),0)
    lvl=np.where(rng.random((4,3))<q,rng.gamma(2,size/2,(4,3)),0)
    v+=np.repeat(np.repeat(lvl,2,axis=0),4,axis=1)*rng.uniform(.5,1.5,(G,N))
    v[:,order]+=add[:,None]; return v
def pot(v,use):
    m=v.sum(1)/3; real=(v[:,order].sum(1)-m)[use].sum()
    s=np.take_along_axis(np.broadcast_to(v,(SH,G,N)),idx,2).sum(2)-m
    return (s[:,use].sum(1)>=real-1e-12).mean()<.01
def run(q,size,add):
    a=b=c=0; allg=np.arange(G)
    for _ in range(T):
        v=values(q,size,add)
        if not pot(v,allg): continue
        a+=1; ex=(v[:,order].mean(1)-v[:,~order].mean(1)).reshape(4,2).sum(1); k=ex.argmax(); own=np.array([2*k,2*k+1])
        if pot(v,np.setdiff1d(allg,own)): b+=1; c+=1; continue
        w=values(q,size,add); v2=v.copy(); v2[own]=w[own]
        if pot(v2,allg) or pot(w,own): b+=1
    return a/T,b/T,c/T
z=np.zeros(G); one=z.copy(); one[4:6]=1
for q,size in((0,1),(.1,2),(.1,5),(.25,5)):
    for name,add in(("nothing",z),("each return 0.75 s",z+.75),("one kind, 2 s a return",one*2)):
        print(f"| {q:.0%} of turns, {size} s a return | {name} | "+" | ".join(f"{x:.2f}" for x in run(q,size,add))+" |",flush=True)
