"""plan12.py clones: how often the short rule for the two time limits (95 of 100 searches within 1 s, 99 of 100 within 2.5 s) is wrong. Made-up searches: the rows' spread as on the copy, scaled until today's form truly answers the named share in time. Each search counts with the middle of its four rounds, and each row with its part of the real searches.
Rule: today's form misses -> nothing asked. Folded keeps it too -> holds. Folded misses -> the next 100 are asked once and the count over all 200 decides. "200 at once" and "400 at once" stand beside it."""
import sys,numpy as np
M=int(sys.argv[1]); W=np.array([4257,1135,4921,7889,7262.]); W/=W.sum(); BASE=np.log(np.array([385,3818,1626,1216,674.])); WIDE=np.array([1.46,1.07,1.08,.89,.77]); PER=np.array([18,9,18,27,28])
g=np.random.default_rng(5); big=[BASE[r]+WIDE[r]*g.normal(0,1,400000) for r in range(5)]; mid=lambda n:np.median(g.normal(0,.22/2**.5,(4,n)),0)
def truth(c): return sum(W[r]*(big[r]+c<0).mean() for r in range(5))
def shift(p):
    lo,hi=-12.,12.
    for _ in range(50): c=(lo+hi)/2; lo,hi=(c,hi) if truth(c)>p else (lo,c)
    return c
for limit,shares in ((.95,(.95,.96,.97,.98)),(.99,(.99,.995))):
    for p in shares:
        c=shift(p)
        for loss in (0,3,6,10,30,100):
            f=np.log(1+loss/100); line=[]
            for first,last in ((1,2),(2,2),(4,4)):
                n_={"not asked":0,"holds":0,"misses":0}; more=0
                for _ in range(M):
                    T,Y=[],[]
                    for r in range(5): n=PER[r]*last; t=c+BASE[r]+WIDE[r]*g.normal(0,1,n); T.append(t+mid(n)<0); Y.append(t+f+g.normal(0,.03,n)+mid(n)<0)
                    share=lambda Z,k:sum(W[r]*Z[r][:PER[r]*k].mean() for r in range(5))
                    say=lambda k:"not asked" if share(T,k)<limit else "holds" if share(Y,k)>=limit else "misses"
                    s=say(first)
                    if s=="misses" and last>first: more+=1; s=say(last)
                    n_[s]+=1
                line.append((f"{100*first}, then {100*last}" if last>first else f"{100*first} at once")+": "+" ".join(f"{k} {v/M:5.1%}" for k,v in n_.items())+(f" (more asked {more/M:5.1%})" if last>first else ""))
            print(f"LIMIT {limit:.0%}, today truly {p:.1%}, folded {loss}% slower = truly {truth(c+f):.1%} | "+" | ".join(line),flush=True)
