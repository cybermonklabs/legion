import numpy as np
rng=np.random.default_rng(51)
n=60000; K=8; Q=4
def draw(q,base,slow=0.0,extra=0.0):
    s=rng.random((n,Q))<q+extra*(1-q)
    return base*(1+slow)*np.exp(.02*rng.normal(size=(n,Q)))*np.where(s,rng.uniform(1.67,6,size=(n,Q)),1)
def disc(a,b):
    d=np.abs(a-b); return (d>=1)&(d>0.25*np.minimum(a,b))
def tries(q,base,**k):
    done=np.zeros((n,Q),bool); best=np.full((n,Q),np.inf); A=B=X=None
    for i in range(3):
        a,b,x=draw(q,base),draw(q,base),draw(q,base,**k); d=disc(a,b); rel=np.abs(a-b)/np.minimum(a,b)
        if A is None: A,B,X=a.copy(),b.copy(),x.copy(); t=np.ones((n,Q),bool)
        else: t=~done&(~d|(rel<best))
        for S,s in((A,a),(B,b),(X,x)): S[t]=s[t]
        best=np.where(t,rel,best); done|=~d
    return A,B,X
def red(a,b,x):
    hi=np.maximum(a,b); return (x>hi+np.abs(a-b))&(x>=hi+.1)&(x>=1.1*hi)
stat={'median':lambda s:np.median(s,axis=1),'second smallest':lambda s:np.sort(s,axis=1)[:,1]}
print("stall share of main | pairs discarded | single returns red though equal | run red though equal, then after one repeat: median ; second smallest | caught after repeat, +25% always in one kind: median ; second smallest")
for base in(4,15):
  for q in(.1,.2,.25,.35):
    a,b=draw(q,base),draw(q,base); p=disc(a,b).mean(); A,B,X=tries(q,base); one=red(A,B,X).mean(); o=[]
    A2,B2,X2=tries(q,base,slow=.25)
    for f in stat.values():
        r=red(f(A),f(B),f(X)).mean(); c=red(f(A2),f(B2),f(X2)).mean(); o.append((1-(1-r)**K,1-(1-r*r)**K,c*c))
    print(f"{base:>2} s {q:.2f} | {p:.2f} | {one:.2f} | {o[0][0]:.2f} -> {o[0][1]:.2f} ; {o[1][0]:.2f} -> {o[1][1]:.3f} | {o[0][2]:.2f} ; {o[1][2]:.2f}")
from math import comb
t=lambda p,k,n: sum(comb(n,i)*p**i*(1-p)**(n-i) for i in range(k,n+1))
for p in(.10,.19,.23,.29,.45): print('| 32 singles, share',p,'mean',round(32*p,1),{k:round(t(p,k,32),3) for k in(12,13,14,15,16)})
A,B,X=tries(.25,15); print('| today: 8 groups, one return each, run red though equal', round(1-(1-red(A,B,X).mean())**8,2))
