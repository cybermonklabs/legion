"""whole_runs2.py folder: two more made-up whole runs in the plan's form, in which the rows differ so much that each weight shows: whole-4 has another truth in every row, whole-5 is slower only in the rows that look back 7 days or more. Made like whole_runs.py."""
import sys,os; sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import verdict_try as T
D=sys.argv[1]
for name,seed,eff in (("whole-4",7404,(1.15,.80,1.05,.95,1.20)),("whole-5",7505,(1.,1.,1.,1.18,1.18))):
    rows=[]
    for b in (0,1):
        for r in T.made(seed+b,n=(48,)*5,eff=list(eff),rounds=(4,4,3,4),shared=.06,failed=5,near=8000.,wide=.5,differ=.03,noise=.6,fixed=17): r=list(r); r[0]+=500*b; r[12]+=100*b; rows.append(r)
    open(f"{D}/{name}.csv","w").write("\n".join(",".join(f"{x:.3f}" if isinstance(x,float) else str(x) for x in r) for r in rows)+"\n"); print(name,len(rows),"lines",sum(r[8]!=200 for r in rows),"without an answer",len({r[12] for r in rows if r[5]==8}),"groups")
