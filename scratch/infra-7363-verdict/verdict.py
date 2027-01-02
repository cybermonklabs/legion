"""verdict.py runs.csv --limit-ms N [--level L] [--batches 3|4] [--stopped FILE] [--list FILE] [--alone] [--draws N] [--end-draws N] [--seed N] [--five share|mean|weighted|plain] [--looks L,L]
The tester's verdict on the folded form, from the plan's words ("No slower", comment 60bb3925, as of 2 January, 05:22Z) and runs.csv alone.
The one look at the end: --level .04 --draws 20000 --end-draws 20000 (.05 if there is no reserve). The reserve, only after "open": --level .01 --batches 4 (or 3).
Columns: search, row, failed in production, form, cold, together, round, ms, status, same, matches, pages read[, group]. No header.
Rounds 0 to 49 count. 50 to 69 are searches asked again, and decide only "today in every round, folded in none". 70 (added searches, row "6 added") and 99 (controls) are left out.
Five at a time belongs to another measurement. Batch 1 is search 1 to 400, batch 2 is 501 to 900, the reserve is 1001 to 1400 (and 1501 to 1900) and counts with --batches 3 (or 4) only; the numbers between them are added searches. What is left out is counted in LEFT.
A round = cold + together + round number. It counts only if each search that this way of running asks has both forms in it.
--stopped: lines "cold,together,round,cause in the folded form (true/false)", written by hand from the measuring program's list of breaks and its log. Such a round never counts, and a cause in the folded form is "not passed". A break with its cause elsewhere, after which the round was asked to its end, needs no line.
--five: how the rows weigh in "all five together": share = the mean of the five rows' own measures, as logarithms, each row by its part of the 25,464 real searches (the plan's words since 2 January, 05:22Z: 4,257, 1,135, 4,921, 7,889, 7,262, the shortest look back first), for both measures, in every way of running, for finished and failed searches; mean = the same with each row alike (the words before); weighted = each search weighs 1/(searches of its row); plain = by number.
An end of an interval: each folded time is shortened by the same factor in every row, and the two forms swap at random, single searches one at a time and whole groups eight at a time. The end is the factor at which the gap that is left is as rare as the level.
"Slower" and missing answers: a whole group swaps its forms in all four ways of running at once. "Slower" decides nothing.
A run without an answer counts with the time limit, and a pair is left out only if neither form answers."""
import argparse, csv, sys
from collections import defaultdict
import numpy as np

WAYS=[(c,t) for c in (True,False) for t in (1,8)]
name=lambda w:("cold" if w[0] else "warm")+(" alone" if w[1]==1 else " eight at a time")

GROUP={}; BATCHES=2; LEFT={}
def load(path,alone=False):
    runs={}; forms=set(); GROUP.clear(); LEFT.clear()
    for r in csv.reader(open(path)):
        if not r or not r[0].strip().isdigit() or int(r[6])>=70 or r[1].startswith('6 '): continue
        if int(r[5]) not in ((1,) if alone else (1,8)): LEFT[f'{r[5]} at a time']=LEFT.get(f'{r[5]} at a time',0)+1; continue
        part,place=divmod(int(r[0])-1,500)
        if part>=BATCHES or place>=400: w='reserve' if part in (2,3) and place<400 else 'added or unknown number'; LEFT[w]=LEFT.get(w,0)+1; continue
        k=(r[4]=="true",int(r[5]),int(r[6]),int(r[0]),"today" if r[3]=="today" else "folded")
        if r[3]!="today": forms.add(r[3])
        if k in runs: sys.exit(f"search {r[0]} stands twice in {name(k[:2])}, round {r[6]}, {r[3]}: the pairs are not clear")
        runs[k]=(float(r[7]),int(r[8])==200,r[1],r[2]=="true")
        if k[1]==8 and k[2]<50: GROUP.setdefault(k[3],set()).add(int(r[12]))
    mixed=[n for n,g in GROUP.items() if len(g)>1]
    if mixed: sys.exit(f"{len(mixed)} searches change their group at eight at a time: the rule needs fixed groups (--alone judges one at a time)")
    if len(forms)!=1: sys.exit(f"one form beside today's is needed, these are there: {sorted(forms)}")
    return runs

def pairs(runs,limit,stopped,skip):
    """way -> search -> [(today ms, folded ms, today answered, folded answered)], and how many full rounds each way has."""
    asked=defaultdict(lambda:defaultdict(set)); facts={}
    for (c,t,turn,n,form),(ms,ok,row,failed) in runs.items():
        facts[n]=(row,failed)
        if turn<50: asked[c,t][turn].add((n,form))
    out,full,dropped={},{},[]
    for w in WAYS:
        out[w]=defaultdict(list); full[w]=0; whole=set().union(*[{n for n,_ in s} for s in asked[w].values()]) if asked[w] else set()
        # a failed search may be asked in fewer rounds than a finished one, so each group is held against itself
        for turn,s in sorted(asked[w].items()):
            if (w[0],w[1],turn) in skip: continue
            here={n for n,_ in s}; groups={facts[n][1] for n in here}
            want={(n,f) for n in whole if facts[n][1] in groups for f in ("today","folded")}
            if (w[0],w[1],turn) in stopped or want-s: dropped.append((w,turn,len(want-s))); continue
            full[w]+=False in groups
            for n in here:
                (a,ao,_,_),(b,bo,_,_)=runs[*w,turn,n,"today"],runs[*w,turn,n,"folded"]
                out[w][n].append((a if ao else max(a,limit),b if bo else max(b,limit),ao,bo))
    again=defaultdict(list)
    for (c,t,turn,n,form),(ms,ok,_,_) in runs.items():
        if turn>=50 and form=="today" and (c,t,turn,n,"folded") in runs: again[(c,t),n].append((ok,runs[c,t,turn,n,"folded"][1],ms))
    return out,full,dropped,facts,again

def middle(v,w=None):
    if w is None: return np.median(v,-1)
    i=np.argsort(v,-1); v=np.take_along_axis(v,i,-1); c=np.cumsum(np.take_along_axis(np.broadcast_to(w,v.shape),i,-1),-1); half=c[...,-1:]/2; e=1e-9
    lo=np.argmax(c>=half-e,-1); hi=np.argmax(c>half+e,-1)
    return (np.take_along_axis(v,lo[...,None],-1)+np.take_along_axis(v,hi[...,None],-1))[...,0]/2

def slowest(a,b,w=None):
    n=a.shape[-1]; k=min(n,max(3,int(n/10+.5))); i=np.argsort(a+b,-1,kind="stable")[...,n-k:]
    x,y=np.take_along_axis(a,i,-1),np.take_along_axis(b,i,-1)
    if w is not None: q=np.take_along_axis(np.broadcast_to(w,a.shape),i,-1); x,y=x*q,y*q
    return np.log(y.sum(-1)/x.sum(-1))

def both(v,a,b): return np.stack([middle(v),slowest(a,b)],-1)

SHARE={"1":4257,"2":1135,"3":4921,"4":7889,"5":7262}

def weigh(names,reading):
    """The rows' weights, adding up to 1: by how many real searches look back that far (share), or the same for each row."""
    w=np.array([SHARE[r[0]] if reading=="share" else 1 for r in names],float); return w/w.sum()

def five(v,a,b,rows,reading):
    if reading=="plain": return both(v,a,b)
    names=sorted(set(rows))
    if reading in ("share","mean"): return np.average([both(v[...,rows==r],a[...,rows==r],b[...,rows==r]) for r in names],0,weights=weigh(names,reading))
    w=np.array([1/np.sum(rows==r) for r in rows]); return np.stack([middle(v,w),slowest(a,b,w)],-1)

ROWSHIFT="alike"

def ends(v,a,b,rows,unit,q,alpha,lim,rng,draws,reading="share"):
    """The limit as a test (way B). Suppose the folded form were exactly L slower: every row is shifted by the same L (with ROWSHIFT "own" also by what its own gap differs from the whole), the slowest tenth is chosen after the shift, then whole units (searches, or groups at eight at a time) swap their forms.
    The upper end is the largest L that this does not refuse: more than alpha of the draws, the measured one among them, show a gap as small as the measured one. The lower end likewise from the other side."""
    at=[np.flatnonzero(rows==r) for r in sorted(set(rows))]; w=weigh(sorted(set(rows)),reading); own=np.array([both(v[i],a[i],b[i])[q] for i in at]); mean=w@own; U,inv=np.unique(unit,return_inverse=True)
    flips=[(rng.random((min(1000,draws-k),len(U)))<.5)[:,inv] for k in range(0,draws,1000)]
    def shares(L):
        s=L+(own-mean if ROWSHIFT=="own" else 0*own); low=high=1; seen=mean-L if ROWSHIFT=="own" else w@np.array([both(v[i]-L,a[i],b[i]*np.exp(-L))[q] for i in at])
        for f in flips:
            t=0
            for k,i in enumerate(at):
                v2,b2,g=v[i]-s[k],b[i]*np.exp(-s[k]),f[:,i]; t=t+w[k]*(middle(np.where(g,-v2,v2)) if q==0 else slowest(np.where(g,b2,a[i]),np.where(g,a[i],b2)))
            low+=(t<=seen+1e-12).sum(); high+=(t>=seen-1e-12).sum()
        return low/(draws+1),high/(draws+1)
    def search(side):
        near,far=0.,.02
        while shares(mean+side*far)[side<0]>alpha and far<2: near,far=far,far*2
        for _ in range(9): half=(near+far)/2; near,far=(half,far) if shares(mean+side*half)[side<0]>alpha else (near,half)
        return mean+side*near
    low,high=shares(np.log(lim)); return search(-1),search(1),low<=alpha,high<=alpha

def judge(runs,limit,reading="share",draws=2000,seed=1,by="rank",stopped={},skip=frozenset(),cold_rounds=3,room=1.1,level=.05,end_draws=4000):
    rng=np.random.default_rng(seed); got,full,dropped,facts,again=pairs(runs,limit,stopped,skip)
    ids=sorted(facts); at={n:i for i,n in enumerate(ids)}; together=np.unique([min(GROUP[n]) if any(w[1]==8 for w in WAYS) and GROUP.get(n) else -n for n in ids],return_inverse=True)[1]; flip=(rng.random((draws,together.max()+1))<.5)[:,together]
    lines,bounds,ranges,single,reasons,opened=[],[],[],[],[],[]
    for w in WAYS:
        if full[w]==0: opened.append(f"{name(w)}: no full round"); 
        if w[0] and 0<full[w]<cold_rounds: opened.append(f"{name(w)}: {full[w]} full rounds, and {cold_rounds} are needed")
        for failed in (False,True):
            kept,none={},0
            for n,p in got[w].items():
                if facts[n][1]!=failed: continue
                q=[x for x in p if x[2] or x[3]]; none+=len(p)-len(q)
                if q: kept[n]=q
            if not kept: continue
            ns=sorted(kept); rows=np.array([facts[n][0] for n in ns]); pos=np.array([at[n] for n in ns])
            v=np.array([np.median([np.log(y/x) for x,y,_,_ in kept[n]]) for n in ns]); a=np.array([np.median([x[0] for x in kept[n]]) for n in ns]); b=np.array([np.median([x[1] for x in kept[n]]) for n in ns])
            single+=[(w,failed,n,facts[n][0],a[i],b[i],v[i]) for i,n in enumerate(ns) if v[i]>0]
            swap=lambda part,g: np.concatenate([g(np.where(f,-v,v)[:,part],np.where(f,b,a)[:,part],np.where(f,a,b)[:,part]) for f in np.array_split(flip[:,pos],max(1,draws//1000))])
            names=sorted(set(rows)); parts=[(r,np.flatnonzero(rows==r)) for r in names]
            for r,i in parts: lines.append((w,failed,r,len(i),none,both(v[i],a[i],b[i]),swap(i,both)))
            lines.append((w,failed,"all five" if len(names)==5 else f"all {len(names)} rows",len(ns),none,five(v,a,b,rows,reading),swap(slice(None),lambda x,y,z:five(x,y,z,rows,reading))))
            if failed: continue
            if len(names)<5: opened.append(f"{name(w)}: only {len(names)} of the five rows have searches")
            unit=np.array([min(GROUP[n]) for n in ns]) if w[1]==8 else np.arange(len(ns)); own=five(v,a,b,rows,reading)
            for what,part,q,lim in [("all five",slice(None),0,1.10),("all five",slice(None),1,1.10)]+[(r,i,0,1.25) for r,i in parts]:
                low,up,holds,over=ends(v[part],a[part],b[part],rows[part],unit[part],q,level,lim,rng,end_draws,reading); bounds.append((w,what,("middle","slowest tenth")[q],up,lim)); ranges.append((own[q] if what=="all five" else middle(v[part]),low,holds,over))
    seen=np.array([l[5] for l in lines]); null=np.stack([l[6] for l in lines],1); sd=null.std(0); sd[sd==0]=np.inf
    if by=="spread": crit=np.quantile((null/sd).max((1,2)),1-level); z=seen/sd
    else:
        # a share = how many of all draws, the measured one among them, show a gap at least as large in this line; z = -log10 of it
        everyone=np.concatenate([null,seen[None]]); up=np.sort(everyone,0); count=draws+1
        rare=lambda x:np.stack([np.stack([(count-np.searchsorted(up[:,i,m],x[...,i,m]-1e-12))/count for m in (0,1)],-1) for i in range(len(lines))],-2)
        most=np.sort((-np.log10(rare(everyone))).max((1,2))); z=-np.log10(rare(seen)); crit=most[int(np.ceil((1-level)*count))-1]
    slower=[(name(l[0]),"failed" if l[1] else "finished",l[2],("middle","slowest tenth")[m],l[3],np.exp(seen[i,m])) for i,l in enumerate(lines) for m in (0,1) if z[i,m]>crit]
    named=["slower: %s, %s searches, %s, %s of %d: %.3f of today's time"%s for s in slower]
    gap=np.zeros(len(ids)); listed=[]; never=[]
    for w in WAYS:
        for n,p in got[w].items():
            t,g=sum(not x[2] for x in p),sum(not x[3] for x in p); gap[at[n]]+=g-sum(not x[2] or x[0]*room>limit for x in p)
            if all(x[2] and x[0]*room<=limit for x in p) and g==len(p):
                more=again[w,n]; rounds=len(p)+len(more)
                if not all(x and not y and ms*room<=limit for x,y,ms in more): pass
                elif rounds>=6: never.append((n,w,float(np.median([x[0] for x in p])))); reasons.append(f"search {n} answers today in all {rounds} rounds and never in the folded form: {name(w)}")
                else: opened.append(f"search {n}, {name(w)}: today always, folded never in {rounds} rounds; six are needed")
            if g>t: listed.append(f"search {n} ({facts[n][0]}), {name(w)}: without an answer {t} times today, {g} times folded, of {len(p)}")
    extra=gap.sum(); chance=((np.where(flip,-gap,gap).sum(1)>=extra-1e-9).sum()+1)/(draws+1) if extra>0 else 1.0
    if chance<=level: reasons.append(f"{extra:.0f} more missing answers in the folded form; by chance in {chance:.1%} of draws")
    reasons+=[f"a round stopped in the folded form: {name(k[:2])}, round {k[2]}" for k,mine in stopped.items() if mine and k not in skip]
    reasons+=[f"{name(w)}, {r}, {m}: at least {np.exp(low)-1:+.1%} at the lower end, {lim-1:.0%} allowed" for (w,r,m,_,lim),(_,low,_,over) in zip(bounds,ranges) if over]
    opened+=[f"{name(w)}, {r}, {m}: at most {np.exp(u)-1:+.1%} at the upper end, {lim-1:.0%} allowed" for (w,r,m,u,lim),(_,_,holds,over) in zip(bounds,ranges) if not holds and not over]
    return dict(verdict="NOT PASSED" if reasons else "OPEN" if opened else "PASSED",reasons=reasons,opened=opened,lines=lines,z=z,crit=crit,bounds=bounds,ranges=ranges,single=sorted(single,key=lambda s:s[4]-s[5]),listed=listed,never=never,named=named,full=full,dropped=dropped,chance=chance,extra=extra)

def main():
    p=argparse.ArgumentParser(); p.add_argument("runs"); p.add_argument("--limit-ms",type=float,required=True); p.add_argument("--five",default="share",choices=("share","mean","weighted","plain")); p.add_argument("--draws",type=int,default=20000)
    p.add_argument("--seed",type=int,default=1); p.add_argument("--by",default="rank",choices=("rank","spread")); p.add_argument("--stopped"); p.add_argument("--list"); p.add_argument("--level",type=float,default=.05); p.add_argument("--looks",help="the levels of the looks, such as .01,.04: batch 1 is search 1 to 499, batch 2 from 501 on; the next look only after OPEN"); p.add_argument("--batches",type=int,default=2,choices=(1,2,3,4)); p.add_argument("--end-draws",type=int,default=4000); p.add_argument("--room",type=float,default=1.1,help="today counts as answering only if this times its time is within the limit"); p.add_argument("--alone",action="store_true",help="judge one search at a time only"); o=p.parse_args()
    global WAYS,BATCHES
    stopped={(r[0]=="true",int(r[1]),int(r[2])):r[3]=="true" for r in csv.reader(open(o.stopped)) if r} if o.stopped else {}
    BATCHES=o.batches; runs=load(o.runs,o.alone)
    if o.alone: WAYS=[w for w in WAYS if w[1]==1]
    batch=lambda n:1+(n-1)//500; levels=[float(x) for x in o.looks.split(",")] if o.looks else [o.level]; there=max(batch(k[3]) for k in runs)
    for b in sorted({batch(k[3]) for k in runs}):
        have={(k[3],v[3]) for k,v in runs.items() if batch(k[3])==b}; print(f"batch {b}: {sum(not f for _,f in have)} finished and {sum(f for _,f in have)} failed searches, {len({min(GROUP[n]) for n,_ in have if GROUP.get(n)})} groups")
    print("left out, in lines:",LEFT or "none")
    for look,level in enumerate(levels,1):
        if look>there: print(f"look {look} needs batch {look}, and the file has {there}"); break
        mine={k:v for k,v in runs.items() if not o.looks or batch(k[3])<=look}; o.level=level
        r=judge(mine,o.limit_ms,o.five,o.draws,o.seed,o.by,stopped,room=o.room,level=level,end_draws=o.end_draws)
        print(f"\n##### look {look} of {len(levels)}: {len({k[3] for k in mine})} searches, each limit at {100*(1-level):g} %: {r['verdict']}")
        report(r,o)
        if r["verdict"]!="OPEN": break

def report(r,o):
    for i,l in enumerate(r["lines"]): print("%-22s %-8s %-18s n=%3d, %d pairs without any answer | middle %.3f (z %.1f) | slowest tenth %.3f (z %.1f)"%(name(l[0]),"failed" if l[1] else "finished",l[2],l[3],l[4],np.exp(l[5][0]),r["z"][i,0],np.exp(l[5][1]),r["z"][i,1]))
    print("slower from z = %.2f on"%r["crit"])
    print(f"the limits, finished searches, folded against today (from, to: each end {100*o.level:g} %), also where a line is slower:")
    for (w,row,m,u,lim),(x,low,holds,_) in zip(r["bounds"],r["ranges"]): print("  %-22s %-18s %-13s %+6.1f%%  from %+6.1f%% to %+6.1f%%  allowed %+.0f%%  %s"%(name(w),row,m,*(100*(np.exp(y)-1) for y in (x,low,u)),100*(lim-1),"holds" if holds else "DOES NOT HOLD"))
    print("limits that do not hold:",sum(not x[2] for x in r["ranges"]),"of",len(r["bounds"]),"| lines that are slower:",len(r["named"]))
    print("full rounds:",{name(w):n for w,n in r["full"].items()}); print("rounds left out:",[(name(w),t,f"{m} runs missing") for w,t,m in r["dropped"]] or "none")
    print(f"missing answers, folded minus today: {r['extra']:.0f}, by chance {r['chance']:.1%}"); [print("  ",x) for x in r["listed"]]
    print(len(r["single"]),"times a single search looks slower; the largest gaps:"); text=["%s, %s, search %d (%s): %.0f -> %.0f ms, %.3f"%(name(s[0]),"failed" if s[1] else "finished",*s[2:6],np.exp(s[6])) for s in r["single"]]; [print("  ",x) for x in text[:10]]
    if o.list: open(o.list,"w").write("\n".join(text)+"\n")
    print("slower, named only:",len(r["named"])); [print("  ",x) for x in r["named"]]
    print("=====",r["verdict"]); [print("  ",x) for x in r["reasons"]+r["opened"]]
if __name__=="__main__": main()
