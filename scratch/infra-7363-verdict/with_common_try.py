"""with_common_try.py folder: made-up runs for with_common.py. A: a good form with equal common pages. B: a form that is faster in the rows with many common pages and slower in the rows without. C: the good form, but it reads 20 % more common pages.
Seen at 4 %: A passes and holds. C passes the measured run and the calculation says open: this is the control that shows what the calculation adds. B, D and E do not pass the measured run either, because its ends widen when the rows differ."""
import sys,os; sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import verdict_try as T
D=sys.argv[1]; os.makedirs(D,exist_ok=True)
def put(name,eff,common):
    rows=[]
    for b in range(2):
        for r in T.made(9900+b,n=(48,24,48,72,72),eff=eff,rounds=(4,4,3,4),shared=.06,failed=5,near=8000.,wide=.5,differ=.03,noise=.3,fixed=18): r=list(r); r[0]+=500*b; r[12]+=100*b; rows.append(r)
    open(f"{D}/{name}.csv","w").write("\n".join(",".join(f"{x:.3f}" if isinstance(x,float) else str(x) for x in r) for r in rows)+"\n")
    done={(r[0],r[3]):r[1] for r in rows}; open(f"{D}/{name}-common.csv","w").write("".join(f"{n},{f},{common(row,f=='today')}\n" for (n,f),row in sorted(done.items())))
good=[1.03]*5
put("A",good,lambda row,today:30000)
put("B",[.82,.82,.82,1.19,1.19],lambda row,today:200000 if row[0] in "123" else 0)
put("C",good,lambda row,today:30000 if today else 36000)
# D, E: milder than B, and with all common pages still 10 % slower over the five rows: the rows with many common pages are a little faster, the rows without are 17.5 % slower.
put("D",[.90,.90,.90,1.175,1.175],lambda row,today:200000 if row[0] in "123" else 0)
put("E",[.95,.95,.95,1.18,1.18],lambda row,today:200000 if row[0] in "123" else 0)
