"""whole_runs.py folder: three made-up whole runs in the plan's form: 480 finished and 50 failed searches in two batches (numbers from 1 and from 501, groups from 0 and from 100), rounds cold 4, warm 3, eight at a time 4 and 4, limit 15 s. Each is another truth; truth.txt is for the end only."""
import sys,os; sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import verdict_try as T, numpy as np
D=sys.argv[1]
for name,seed,eff,near,change in (("whole-1",7101,(1.03,1.02,1.05,1.0,1.04),6000.,None),("whole-2",7202,(1.07,1.05,1.09,1.06,1.08),9000.,"lost"),("whole-3",7303,(1.0,1.0,1.0,1.0,1.30),9000.,None)):
    rows=[]
    for b in (0,1):
        for r in T.made(seed+b,n=(48,)*5,eff=list(eff),rounds=(4,4,3,4),shared=.06,failed=5,near=near,wide=.5,differ=.03,noise=.6,fixed=17): r=list(r); r[0]+=500*b; r[12]+=100*b; rows.append(r)
    if change=="lost":
        g=np.random.default_rng(5); who=set(g.choice([n for n in sorted({r[0] for r in rows}) if n%55>5],14,replace=False).tolist())
        for r in rows:
            if r[0] in who and r[3]!="today" and g.random()<.3: r[7],r[8]=15000.,503
    open(f"{D}/{name}.csv","w").write("\n".join(",".join(f"{x:.3f}" if isinstance(x,float) else str(x) for x in r) for r in rows)+"\n"); print(name,len(rows),"lines",sum(r[8]!=200 for r in rows),"without an answer",len({r[12] for r in rows if r[5]==8}),"groups")
