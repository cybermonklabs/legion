import numpy as np
rng=np.random.default_rng(3)
def rets(n,p=.3):
    k=(rng.random(n)<p)*(1+rng.poisson(3.3,n)); return np.array([rng.lognormal(-1.4,.75,x).clip(.1).sum() for x in k])
h,m=32,64; R=1500; P=400
def red(a,b):
    pool=np.concatenate([a,b]); g=np.concatenate([np.repeat(np.arange(8),4),np.repeat(np.arange(8),8)])
    obs=a.sum(); tot=0
    keys=rng.random((P,h+m))
    s=np.zeros(P)
    for i in range(8):
        idx=np.where(g==i)[0]; o=np.argsort(keys[:,idx],axis=1)[:,:4]; s+=pool[idx][o].sum(1)
    return (1+(s>=obs-1e-9).sum())/(P+1)<=.01
x=rets(200000); print('| model of main: mean stall per return %.2f s, longest single-return total 99%% %.1f s'%(x.mean(),np.quantile(x,.99)))
for add in (0,.25,.5,.75,1.0,1.5):
    print('| every return of the head stalls %.2f s more: red in %.2f'%(add,np.mean([red(rets(h)+add,rets(m)) for _ in range(R)])))
w=lambda n:[rng.lognormal(-1.4,.75,1+rng.poisson(3.3)).max() if rng.random()<.3 else 0 for _ in range(n)]
print('| a wait of 1 s or more somewhere in 32 returns of a head equal to main: %.2f'%np.mean([max(w(32))>=1 for _ in range(1500)]), '; of 5 s: %.3f'%np.mean([max(w(32))>=5 for _ in range(1500)]))
print("| head's highest count above main's highest, 4 against 8 returns, per group: %.2f, in any of 8: %.2f"%((lambda q:(q,1-(1-q)**8))(np.mean([rets(4).max()>rets(8).max() for _ in range(6000)]))))
