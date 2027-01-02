"""with_common.py runs.csv common.csv --limit-ms N --level L --page-alone MS --page-eight MS [--batches N] [--draws N] [--end-draws N] [--parts .1,.5,1]
The second calculation of the cold limits. In the timed cold rounds only the pages that one form reads alone come from disk. Here each cold time also gets that search's common pages in that form, times the measured time per page: a tenth, half and all of them.
common.csv: search, form (today or the folded form's name), different common pages[, answered (true or false)]. No header. A finished search without a line for a form stops the program; failed searches are not judged here and need none.
A count from a search that got no answer is too low. For today's form that is the strict side and it stays; the folded form then counts with at least today's pages.
A run without an answer counts with the time limit plus the same addition. Missing answers are judged on the measured run, by verdict.py, and not here. Only the cold limits for finished searches count, by verdict.py's own rule.
The answer is HOLDS or OPEN, never "not passed": "passed" needs the measured run and this calculation, and "not passed" comes from the measured run alone. OPEN here after a measured "passed" means that the reserve decides, by both again."""
import argparse, csv, os, sys
sys.path.insert(0,os.path.dirname(os.path.abspath(__file__)))
import numpy as np, verdict as V
p=argparse.ArgumentParser(); p.add_argument("runs"); p.add_argument("common")
for x in ("--limit-ms","--level","--page-alone","--page-eight"): p.add_argument(x,type=float,required=True)
p.add_argument("--batches",type=int,default=2); p.add_argument("--draws",type=int,default=1000); p.add_argument("--end-draws",type=int,default=20000); p.add_argument("--parts",default=".1,.5,1"); o=p.parse_args()
side=lambda f:"today" if f=="today" else "folded"
pages={}; cut=set()
for r in csv.reader(open(o.common)):
    if not r: continue
    k=(int(r[0]),side(r[1]))
    if k in pages: sys.exit(f"search {k[0]}, {k[1]} stands twice in the common pages")
    pages[k]=float(r[2])
    if len(r)>3 and r[3].strip().lower()!="true": cut.add(k)
V.BATCHES=o.batches; runs={k:v for k,v in V.load(o.runs).items() if k[0] and k[2]<50 and not v[3]}; V.WAYS=[w for w in V.WAYS if w[0]]
lacking={(k[3],k[4]) for k in runs}-set(pages)
if lacking: sys.exit(f"{len(lacking)} searches and forms have no count of common pages, such as {sorted(lacking)[:3]}")
for n,f in cut:
    if f=="folded" and (n,"today") in pages: pages[n,f]=max(pages[n,f],pages[n,"today"])
print("counts from searches without an answer: today",sum(f=="today" for _,f in cut),"| folded",sum(f=="folded" for _,f in cut))
facts={k[3]:(v[2],v[3]) for k,v in runs.items()}
print("common pages, finished searches, mean per search: today, folded, searches in which the folded form reads more")
for row in sorted({f[0] for f in facts.values()}):
    n=[i for i,f in facts.items() if f[0]==row and not f[1]]; a,b=(np.array([pages[i,s] for i in n]) for s in ("today","folded")); print("  %-18s %9.0f %9.0f   %d of %d"%(row,a.mean(),b.mean(),(b>a).sum(),len(n)))
answers=[]
for part in [float(x) for x in o.parts.split(",")]:
    add={1:part*o.page_alone,8:part*o.page_eight}
    more={k:((v[0] if v[1] else max(v[0],o.limit_ms))+pages[k[3],k[4]]*add[k[1]],*v[1:]) for k,v in runs.items()}
    r=V.judge(more,o.limit_ms,"share",o.draws,1,"rank",{},level=o.level,end_draws=o.end_draws)
    print(f"\n{part:.0%} of the common pages from disk (from, to: each end {100*o.level:g} %)")
    for (w,row,m,u,lim),(x,low,holds,over) in zip(r["bounds"],r["ranges"]): print("  %-22s %-18s %-13s %+6.1f%%  from %+6.1f%% to %+6.1f%%  allowed %+.0f%%  %s"%(V.name(w),row,m,*(100*(np.exp(y)-1) for y in (x,low,u)),100*(lim-1),"holds" if holds else "TOO SLOW" if over else "NOT SHOWN"))
    answers.append("HOLDS" if all(x[2] for x in r["ranges"]) and all(r["full"][w] for w in V.WAYS) else "OPEN"); print("  ->",answers[-1],"| full rounds",{V.name(w):n for w,n in r["full"].items()})
print("===== second calculation:","OPEN" if "OPEN" in answers else "HOLDS")
