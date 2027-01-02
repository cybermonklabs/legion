"""with_common.py runs.csv common.csv --limit-ms N --level L --cold cold.csv [--page-alone MS --page-eight MS] [--batches N] [--draws N] [--end-draws N] [--parts .1,.5,1]
The second calculation of the cold limits. In the timed cold rounds only the pages that one form reads alone come from disk. Here each cold time also gets that search's common pages in that form, times the measured time per page: a tenth, half and all of them.
common.csv: search, form (today or the folded form's name), different common pages[, answered (true or false)[, different own pages]]. No header. A finished search without a line for a form stops the program; failed searches are not judged here and need none.
A count from a search that got no answer is too low. For today's form that is the strict side and it stays; the folded form then counts with at least today's pages.
cold.csv: search (at eight at a time: group), form, at a time, round, common pages from disk, own pages from disk, ms reading. No header. The time per page of a way is all ms by all pages of its cold rounds, both forms together; --page-alone and --page-eight replace it.
The page time of the two forms: pages that one form finds in the system's memory make it look faster. So if the folded form's ms per own page, over all cold rounds of a way, is shorter than today's, each folded cold time also gets the difference times its own pages (alone: what the search read in that round; eight at a time: the mean of its cold rounds alone), and the limits are also held without common pages. If it is not shorter, nothing is added.
A run without an answer counts with the time limit plus the same addition. Missing answers are judged on the measured run, by verdict.py, and not here. Only the cold limits for finished searches count, by verdict.py's own rule.
The answer is HOLDS or OPEN, never "not passed": "passed" needs the measured run and this calculation, and "not passed" comes from the measured run alone. OPEN here after a measured "passed" means that the reserve decides, by both again."""
import argparse, csv, os, sys
sys.path.insert(0,os.path.dirname(os.path.abspath(__file__)))
import numpy as np, verdict as V
p=argparse.ArgumentParser(); p.add_argument("runs"); p.add_argument("common")
for x in ("--limit-ms","--level"): p.add_argument(x,type=float,required=True)
p.add_argument("--cold"); p.add_argument("--page-alone",type=float); p.add_argument("--page-eight",type=float)
p.add_argument("--batches",type=int,default=2); p.add_argument("--draws",type=int,default=1000); p.add_argument("--end-draws",type=int,default=20000); p.add_argument("--parts",default=".1,.5,1"); o=p.parse_args()
side=lambda f:"today" if f=="today" else "folded"
pages={}; cut=set(); whole={}
for r in csv.reader(open(o.common)):
    if not r: continue
    k=(int(r[0]),side(r[1]))
    if k in pages: sys.exit(f"search {k[0]}, {k[1]} stands twice in the common pages")
    pages[k]=float(r[2])
    if len(r)>3 and r[3].strip().lower()!="true": cut.add(k)
    if len(r)>4: whole[k]=float(r[4])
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
own={}; slip={1:0.,8:0.}; page={1:o.page_alone,8:o.page_eight}
if o.cold:
    total={(t,f):[0.,0.,0.] for t in (1,8) for f in ("today","folded")}
    for r in csv.reader(open(o.cold)):
        if not r or int(r[3])>=50 or int(r[2]) not in (1,8): continue
        n,f,t=int(r[0]),side(r[1]),int(r[2])
        if (n//100 if t==8 else (n-1)//500)>=o.batches: continue
        q=total[t,f]; q[0]+=float(r[4]); q[1]+=float(r[5]); q[2]+=float(r[6])
        if t==1: own.setdefault((n,f),{})[int(r[3])]=float(r[5])
    for t in (1,8):
        a,b=total[t,"today"],total[t,"folded"]
        if not a[1] or not b[1]: sys.exit(f"{t} at a time: no own pages from disk in {o.cold}")
        each=[q[2]/(q[0]+q[1]) for q in (a,b)]; slip[t]=max(0.,each[0]-each[1]); page[t]=page[t] or (a[2]+b[2])/(a[0]+a[1]+b[0]+b[1])
        print("cold, %d at a time: ms a page today %.4f, folded %.4f, both %.4f | common pages of all from disk: today %.3f%%, folded %.3f%% | added to the folded form: %.4f ms a page"%(t,*each,page[t],*(100*q[0]/(q[0]+q[1]) for q in (a,b)),slip[t]))
    if whole: print("own pages that a cold round alone read from disk, of the different ones that the search needs: "+", ".join("%s %.1f%%"%(f,100*sum(sum(own[k].values())/len(own[k]) for k in both)/sum(whole[k] for k in both)) for f in ("today","folded") for both in [[k for k in own if k[1]==f and whole.get(k)]] if both))
    lost={k[3] for k in runs if (k[3],"folded") not in own}
    if any(slip.values()) and lost: sys.exit(f"{len(lost)} searches have no own pages of the folded form in {o.cold}, such as {sorted(lost)[:3]}")
if not (page[1] and page[8]): sys.exit("the time per page is missing: give --cold, or --page-alone and --page-eight")
def read(k):
    """The folded form's own pages from disk for one cold time."""
    q=own[k[3],"folded"]
    if k[1]==1 and k[2] not in q: sys.exit(f"search {k[3]}, round {k[2]} has no own pages of the folded form in {o.cold}")
    return q[k[2]] if k[1]==1 else sum(q.values())/len(q)
answers=[]
for part in ([0.] if any(slip.values()) else [])+[float(x) for x in o.parts.split(",")]:
    add={1:part*page[1],8:part*page[8]}
    more={k:((v[0] if v[1] else max(v[0],o.limit_ms))+pages[k[3],k[4]]*add[k[1]]+(read(k)*slip[k[1]] if k[4]=="folded" and slip[k[1]] else 0.),*v[1:]) for k,v in runs.items()}
    r=V.judge(more,o.limit_ms,"share",o.draws,1,"rank",{},level=o.level,end_draws=o.end_draws)
    print(f"\n{part:.0%} of the common pages from disk{', the folded page time made equal' if any(slip.values()) else ''} (from, to: each end {100*o.level:g} %)")
    for (w,row,m,u,lim),(x,low,holds,over) in zip(r["bounds"],r["ranges"]): print("  %-22s %-18s %-13s %+6.1f%%  from %+6.1f%% to %+6.1f%%  allowed %+.0f%%  %s"%(V.name(w),row,m,*(100*(np.exp(y)-1) for y in (x,low,u)),100*(lim-1),"holds" if holds else "TOO SLOW" if over else "NOT SHOWN"))
    answers.append("HOLDS" if all(x[2] for x in r["ranges"]) and all(r["full"][w] for w in V.WAYS) else "OPEN"); print("  ->",answers[-1],"| full rounds",{V.name(w):n for w,n in r["full"].items()})
print("===== second calculation:","OPEN" if "OPEN" in answers else "HOLDS")
