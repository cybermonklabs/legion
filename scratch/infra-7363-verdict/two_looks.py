import sys,os; sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import verdict_try as T
rows=[]
for b in (0,1):
    for r in T.made(300+b,n=(48,)*5,eff=[float(sys.argv[2])]*5,rounds=(4,4,3,4),shared=.06,failed=5,near=9000.,wide=.5,differ=.03,noise=.6,fixed=17): r=list(r); r[0]+=500*b; r[12]+=100*b; rows.append(r)
open(sys.argv[1],"w").write("\n".join(",".join(map(str,r)) for r in rows))
