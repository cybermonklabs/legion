"""whole_runs3.py folder: a made-up whole run with the searches split by weight (48, 24, 48, 72, 72 finished and 5 failed of each row in a batch). whole-6 holds batches 1 and 2, whole-7 the same lines and the reserve, batches 3 and 4 (numbers from 1001 and 1501, groups from 200 and 300, no failed searches)."""
import sys,os; sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import verdict_try as T
D=sys.argv[1]; rows=[]
def put(name): open(f"{D}/{name}.csv","w").write("\n".join(",".join(f"{x:.3f}" if isinstance(x,float) else str(x) for x in r) for r in rows)+"\n"); print(name,len(rows),"lines",sum(r[8]!=200 for r in rows),"without an answer",len({r[0] for r in rows}),"searches",len({r[12] for r in rows if r[5]==8}),"groups")
for b in range(4):
    for r in T.made(7606+b,n=(48,24,48,72,72),eff=[1.07,1.12,1.03,1.05,1.06],rounds=(4,4,3,4),shared=.06,failed=5 if b<2 else 0,near=8000.,wide=.5,differ=.03,noise=.6,fixed=18 if b<2 else 17): r=list(r); r[0]+=500*b; r[12]+=100*b; rows.append(r)
    if b==1: put("whole-6")
put("whole-7")
