"""share.py runs.csv --limit-ms N --level L [--batches N] [--draws N] [--end-draws N]
Down to which share of today's time do the limits still hold, if the search gets faster in the part that both forms need, and the folded form's loss in milliseconds stays?
First answer: the loss at the upper end of its interval, divided by the limit (10 % for the five rows, 25 % for a single row). No loss at the upper end: any share.
Second answer, to test the first: each run of a search loses the same milliseconds in both forms, so that today's middle time of that search shrinks to the share, and verdict.py's own limits are read again just above and well below it. Runs that would fall under a fiftieth of today's time are held there and counted.
This is a forecast and no proof: it takes every search to get faster by the same share. If the searches gain unequally, the limits can break at a higher share. A way without a loss is not tested. It decides nothing about the verdict: that is verdict.py on the measured times."""
import argparse, os, sys
sys.path.insert(0,os.path.dirname(os.path.abspath(__file__)))
from collections import defaultdict
import numpy as np, verdict as V
p=argparse.ArgumentParser(); p.add_argument("runs"); p.add_argument("--limit-ms",type=float,required=True); p.add_argument("--level",type=float,required=True); p.add_argument("--batches",type=int,default=2); p.add_argument("--draws",type=int,default=1000); p.add_argument("--end-draws",type=int,default=20000); o=p.parse_args()
V.BATCHES=o.batches; runs={k:v for k,v in V.load(o.runs).items() if k[2]<50 and not v[3]}
judge=lambda r:V.judge(r,o.limit_ms,"share",o.draws,1,"rank",{},level=o.level,end_draws=o.end_draws)
def lines(r): return {(w,row,m):(u,lim,holds) for (w,row,m,u,lim),(_,_,holds,_) in zip(r["bounds"],r["ranges"])}
first=lines(judge(runs)); need={k:max(0.,(np.exp(u)-1)/(lim-1)) for k,(u,lim,_) in first.items()}
times=defaultdict(list)
for k,v in runs.items():
    if k[4]=="today": times[k[0],k[1],k[3]].append(v[0] if v[1] else max(v[0],o.limit_ms))
usual={k:float(np.median(t)) for k,t in times.items()}
def faster(share):
    held=0; out={}
    for k,v in runs.items():
        m=usual[k[0],k[1],k[3]]; t=(v[0] if v[1] else max(v[0],o.limit_ms))-(1-share[k[0],k[1]])*m; held+=t<m/50; out[k]=(max(t,m/50),*v[1:])
    V_limit=o.limit_ms; r=V.judge(out,1e-9,"share",o.draws,1,"rank",{},level=o.level,end_draws=o.end_draws); return lines(r),held
most={(c,t):max([need[k] for k in need if k[0]==(c,t)]) for c,t in V.WAYS}
print(f"the limits hold down to this share of today's time (upper end at {100*(1-o.level):g} %); over 100 %: they do not hold today")
for w in V.WAYS:
    print(" ",V.name(w),"| all limits: %.0f%%"%(100*most[w]) if most[w] else "| all limits: any share","|",", ".join("%s %s %s"%(row,m,"any" if not need[k] else "%.0f%%"%(100*need[k])) for k in need for (_,row,m) in [k] if k[0]==w and row=="all five"),"| highest single row: %s"%max(("%.0f%% (%s)"%(100*need[k],k[1]) for k in need if k[0]==w and k[1]!="all five"),key=lambda s:float(s.split("%")[0])))
for name,f in (("a tenth above",1.1),("half of it",.5)):
    share={w:min(1.,max(.05,most[w]*f)) if most[w] else 1. for w in V.WAYS}; after,held=faster(share)
    print(f"tested at {name}:",", ".join("%s at %.0f%%: %s"%(V.name(w),100*share[w],"holds" if all(h for k,(_,_,h) in after.items() if k[0]==w) else "does not hold") for w in V.WAYS if most[w]) or "nothing, no way loses","| runs held at a fiftieth:",held)
