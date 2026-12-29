import numpy as np
rng=np.random.default_rng(14615)
T=3; n=40000; K=5; Q=4
def draw(sig,rho,base,add=0.0):
    c=rng.normal(size=(n,Q,1)); e=rng.normal(size=(n,Q,T))
    return base*np.exp(sig*(np.sqrt(rho)*c+np.sqrt(1-rho)*e))+add
def disc(a,b):
    d=np.abs(a-b); return ((d>=1)&(d>0.25*np.minimum(a,b))).any(-1)
def tries(sig,rho,base,add):
    A=B=X=None; done=np.zeros((n,Q),bool); best=np.full((n,Q),np.inf)
    for k in range(3):
        a,b,x=draw(sig,rho,base),draw(sig,rho,base),draw(sig,rho,base,add)
        d=disc(a,b); rel=(np.abs(a-b)/np.minimum(a,b)).max(-1)
        if A is None: A,B,X=a.copy(),b.copy(),x.copy(); take=np.ones((n,Q),bool)
        else: take=~done&((~d)|(rel<best))
        for S,s in ((A,a),(B,b),(X,x)): S[take]=s[take]
        best=np.where(take,rel,best); done|=~d
    return A,B,X
def red(a,b,x):
    hi=np.maximum(a,b); return ((x>hi+np.abs(a-b))&(x>=hi+0.1)&(x>=1.1*hi)).any(-1)
print("base, spread | run red though equal, each return alone (20x3) | by the median of a kind's four (5x3) | same, after one rerun of a red kind | caught: +25 % in one kind / +50 %")
for base in (3,10,31):
  for sig in (0.05,0.10,0.15,0.20,0.30):
    a,b,x=tries(sig,.7,base,0); f1=red(a,b,x).mean(); med=lambda s:np.median(s,axis=1); f=red(med(a),med(b),med(x)).mean()
    q=[]
    for add in (.25,.5):
        a,b,x=tries(sig,.7,base,add*base); q.append(red(med(a),med(b),med(x)).mean()**2)
    print(f"{base:>2} s {sig:.2f} | {1-(1-f1)**20:.2f} | {1-(1-f)**K:.2f} | {1-(1-f*f)**K:.2f} | {q[0]:.2f} / {q[1]:.2f}")
