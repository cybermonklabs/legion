"""plan13.py clones case...: the short look of c-words-on. SPLIT searches (18, 9, 18, 27, 28), one at a time, from memory and from disk, in pairs, ROUNDS rounds each. Four values count as measured, no interval: the middle and the slowest tenth over the five rows, weighted as in c-words-speed, in each of the two ways. All at most 10 %: holds. Else the next 100 are asked once and the values over all 200 decide. Beside it the plain count over 200 and over 400 at once, and the slowest tenth taken over all searches together instead of row by row."""
import sys,os,json,collections; sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import verdict as V, numpy as np
SHARE=np.array([4257,1135,4921,7889,7262.]); SHARE/=SHARE.sum(); SPLIT=np.array([18,9,18,27,28]); BASE=np.array([385,3818,1626,1216,674.]); WIDE=np.array([1.46,1.07,1.08,.89,.77]); K=4*SPLIT; row=np.repeat(np.arange(5),K); part=np.concatenate([np.repeat(np.arange(4),n) for n in SPLIT]); REAL=json.load(open("noise3.json")); M=int(sys.argv[1]); OFF=int(os.environ.get("OFFSET","0")); TOP=np.log(1.1)
# loss in the middle, and how much more the slowest tenth of today's searches loses
CASES={"equal":(0,0),"3":(3,0),"5":(5,0),"7":(7,0),"10":(10,0),"12":(12,0),"15":(15,0),"20":(20,0),"30":(30,0),"0, slowest tenth 20":(0,20),"3, slowest tenth 20":(3,20),"3, slowest tenth 30":(3,30)}
CASES.update({f"{k}, only from disk":(*v,"true/1") for k,v in {"12":(12,0),"15":(15,0),"20":(20,0),"0, slowest tenth 20":(0,20),"0, slowest tenth 30":(0,30),"0, slowest tenth 50":(0,50)}.items()})
WAYS=("true/1","false/1"); ROUNDS=tuple(map(int,os.environ.get("ROUNDS","1 2 4").split()))
def value(v,a,b,r):
    i=[np.flatnonzero(r==k) for k in range(5)]; mid=SHARE@np.array([V.middle(v[j]) for j in i]); slow=SHARE@np.array([V.slowest(a[j],b[j]) for j in i]); return mid,slow,float(V.slowest(a,b))
for case in sys.argv[2:] or CASES:
    loss,tail,*only=CASES[case]
    for turns in ROUNDS:
        c=collections.Counter(); off=[]
        for m in range(OFF,OFF+M):
            g=np.random.default_rng(1000*m+7); z=g.normal(0,1,len(row)); z2=z.copy(); t=BASE[row]*np.exp(z*WIDE[row])
            while (t>15000).any(): i=t>15000; z2[i]=g.normal(0,1,i.sum()); t[i]=BASE[row[i]]*np.exp(z2[i]*WIDE[row[i]])
            own0=g.normal(0,.03,len(row)); slower=np.log(1+loss/100)+np.log(1+tail/100)*(z2>1.2816); got=collections.defaultdict(list)
            for way in WAYS:
                own=own0+(slower if not only or way in only else 0); pool=REAL[way]; e=np.empty((2,len(row),turns))
                for q in range(len(row)): p=np.array(pool[g.integers(len(pool))]); e[:,q]=p[g.permutation(len(p))[:turns]].T[::1 if g.random()<.5 else -1]
                x=np.log(t)[:,None]+e[0]; y=(np.log(t)+own)[:,None]+e[1]; v,a,b=np.median(y-x,1),np.exp(np.median(x,1)),np.exp(np.median(y,1))
                for n in (1,2,4): s=part<n; got[n].append(value(v[s],a[s],b[s],row[s]))
            good={n:all(mid<=TOP and slow<=TOP for mid,slow,_ in w) for n,w in got.items()}; whole={n:all(mid<=TOP and al<=TOP for mid,_,al in w) for n,w in got.items()}
            c["100"]+=good[1]; c["rule"]+=good[1] or good[2]; c["200"]+=good[2]; c["400"]+=good[4]; c["rule, slowest of all together"]+=whole[1] or whole[2]; off.append([got[1][0][0],got[1][0][1]])
        sd=100*np.std(off,0); print(f"CASE {case} % slower, rounds {turns}, {M} clones: "+" | ".join(f"{k} {c[k]/M:6.1%}" for k in ("100","rule","200","400","rule, slowest of all together"))+f" | spread of one value from disk: middle {sd[0]:.1f}, slowest tenth {sd[1]:.1f} points",flush=True)
