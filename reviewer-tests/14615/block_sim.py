import numpy as np
rng=np.random.default_rng(8612)
G=8; H=4; N=12            # 8 groups (4 kinds x 2 sizes); per group: main 4, head 4, main 4, in this order
SH=1500
order=np.array([0]*4+[1]*4+[0]*4,bool)
def values(turns_noisy,size,add=None):
    # short pauses as in the trial: 3 of 10 returns with a few waits, mean about 0.42 s a return
    v=np.where(rng.random((G,N))<.3, rng.gamma(2,.7,(G,N)),0)
    # a noisy stretch covers one turn of one group (4 returns in a row)
    noisy=rng.random((G,3))<turns_noisy
    lvl=np.where(noisy,rng.gamma(2,size/2,(G,3)),0)
    v+=np.repeat(lvl,4,axis=1)*rng.uniform(.5,1.5,(G,N))
    if add is not None: v[:,order]+=add[:,None]
    return v
idx=np.argsort(rng.random((SH,G,N)),axis=2)[:,:,:H]
def pot(v,use):
    real=(v[:,order].sum(1)-v.sum(1)/3)[use].sum()
    s=np.take_along_axis(np.broadcast_to(v,(SH,G,N)),idx,2).sum(2)-v.sum(1)/3
    return (s[:,use].sum(1)>=real-1e-12).mean()<.01
def run(q,size,add,T=700):
    old=new=fin=0
    for _ in range(T):
        v=values(q,size,add); allg=np.arange(G)
        if not pot(v,allg): continue
        old+=1
        ex=v[:,order].mean(1)-v[:,~order].mean(1); worst=ex.argmax()
        if pot(v,np.delete(allg,worst)): new+=1; fin+=1; continue
        k=worst//2                                  # the kind runs again, both sizes, on another node
        w=values(q,size,add); v2=v.copy(); v2[2*k:2*k+2]=w[2*k:2*k+2]
        alone=pot(w,np.array([2*k,2*k+1]))
        if pot(v2,allg) or alone: new+=1
    return old/T,new/T,fin/T
z=np.zeros(G); one=z.copy(); one[4:6]=1
print("| noisy turns, size | what is slower | red by the first pot | red in the end | of these, at once |")
for q,size in((0,1),(.1,2),(.2,2),(.1,5),(.25,5)):
    for name,add in(("nothing",z),("each return 0.75 s",z+.75),("one kind 1.5 s",one*1.5),("one kind 3 s",one*3)):
        a,b,c=run(q,size,add); print(f"| {q:.0%}, {size} s | {name} | {a:.2f} | {b:.2f} | {c:.2f} |",flush=True)
