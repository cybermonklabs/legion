import numpy as np
rng=np.random.default_rng(8612)
R=20; T=3; n=60000
def draw(sig,rho,base,add=0.0):
    c=rng.normal(size=(n,1)); e=rng.normal(size=(n,T))
    return base*np.exp(sig*(np.sqrt(rho)*c+np.sqrt(1-rho)*e))+add
def disc(a,b):
    d=np.abs(a-b); return ((d>=1)&(d>0.25*np.minimum(a,b))).any(1)
def red(x,ref,room): return ((x>ref+room)&(x>=ref+0.1)&(x>=1.1*ref)).any(1)
def run(sig,rho,base,add,last):
    done=np.zeros(n,bool); out=np.zeros(n,bool); best=np.full(n,np.inf); br=np.zeros(n,bool)
    for k in range(3):
        a,b,x=draw(sig,rho,base),draw(sig,rho,base),draw(sig,rho,base,add)
        d=disc(a,b); D=np.abs(a-b); hi=np.maximum(a,b); lo=np.minimum(a,b)
        usual=red(x,hi,D); cap=np.minimum(D,np.maximum(1,0.25*lo)); capped=red(x,lo+cap,cap)
        rel=(D/lo).max(1); m=rel<best; best=np.where(m,rel,best); br=np.where(m,capped,br)
        now=~done&~d; out[now]=usual[now]
        if k==2: l=~done&d; out[l]=(red(x,lo,0*D) if last=='smaller' else br)[l]
        done|=now
    return out,(~done).mean() if False else out.mean()
def lastshare(sig,rho,base):
    p=disc(draw(sig,rho,base),draw(sig,rho,base)).mean(); return p,p**3*R
print("base s, spread | tries discarded | returns (of 20) at the last-try rule | P(run red though equal to main): smaller / best try, capped | with ONE rerun of a red return: smaller / best | P(caught) of +50% in one return: smaller / best")
for base in (3,10,31):
  for sig in (0.10,0.15,0.20,0.30):
    p,k=lastshare(sig,.7,base); r=[]
    for last in ('smaller','best'):
        f=run(sig,.7,base,0,last)[1]; q=run(sig,.7,base,.5*base,last)[1]
        r.append((1-(1-f)**R,1-(1-f*f)**R,q))
    print(f"{base:>2} s {sig:.2f} | {p:.2f} | {k:.1f} | {r[0][0]:.2f} / {r[1][0]:.2f} | {r[0][1]:.2f} / {r[1][1]:.2f} | {r[0][2]:.2f} / {r[1][2]:.2f}")
