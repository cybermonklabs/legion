"""with_common_try2.py folder: made-up cold.csv files for the page time. F: the folded form is really 20 % slower and reads 20 % more own pages, but finds a quarter of them in the system's memory (.35 ms a page in place of .46), so it looks 8.7 % faster. G: the same times, and both forms need .46 ms a page: a form that is really faster. H: a folded page takes longer than today's."""
import sys,os; sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import numpy as np, verdict_try as T
D=sys.argv[1]; os.makedirs(D,exist_ok=True); rows=[]
for b in range(2):
    for r in T.made(9950+b,n=(48,24,48,72,72),eff=[.913]*5,rounds=(4,4,3,4),shared=.06,failed=5,near=8000.,wide=.5,differ=.03,noise=.3,fixed=18): r=list(r); r[0]+=500*b; r[12]+=100*b; rows.append(r)
open(f"{D}/F.csv","w").write("\n".join(",".join(f"{x:.3f}" if isinstance(x,float) else str(x) for x in r) for r in rows)+"\n")
times={}; group={}
for r in rows:
    if r[4]=="true" and r[5]==1 and r[3]=="today": times.setdefault(r[0],[]).append(r[7])
    if r[4]=="true" and r[5]==8: group.setdefault(r[12],set()).add(r[0])
P={n:float(np.median(t))/.46 for n,t in times.items()}; form=next(r[3] for r in rows if r[3]!="today")
open(f"{D}/common.csv","w").write("".join(f"{n},{f},20000,true\n" for n in sorted(P) for f in ("today",form)))
for name,today,folded,more in (("F",.46,.35,1.2),("G",.46,.46,.913),("H",.40,.46,.8)):
    with open(f"{D}/{name}-cold.csv","w") as out:
        for turn in range(4):
            for n in sorted(P):
                for f,ms,k in (("today",today,1),(form,folded,more)): out.write(f"{n},{f},1,{turn},0,{P[n]*k:.0f},{P[n]*k*ms:.3f}\n")
            for g,ns in sorted(group.items()):
                for f,ms,k in (("today",today,1),(form,folded,more)): q=sum(P[n] for n in ns)*k; out.write(f"{g},{f},8,{turn},0,{q:.0f},{q*ms:.3f}\n")
