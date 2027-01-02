"""verdict_try.py: writes made-up runs.csv files whose truth is known, and holds verdict.py against them."""
import sys, numpy as np, tempfile, os, itertools
sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import verdict as V
ROWS=["1 under 1 hour","2 to 1 day","3 to 7 days","4 to 30 days","5 over 30 days"]; BASE=[250,500,800,1220,1500]; LIMIT=15000
def made(seed,n=(98,36,34,36,36),eff=(1,1,1,1,1),noise=1.,differ=.05,shared=0.,size=40,rounds=4,failed=1,near=14000.,wide=0.,heavy=None,fixed=15,change=None):
    """noise 1 = measured on the build machine, today's form beside itself (1 January, 23:51Z). shared = the part of eight at a time's noise that a whole group run has in common, per form, round and group of `size` searches."""
    # rounds: one number, or (cold alone, cold eight, warm alone, warm eight). heavy=(ms, factor): searches that take longer than ms today need factor times as long folded.
    each=dict(zip(((1,1),(1,8),(0,1),(0,8)),rounds if isinstance(rounds,tuple) else (rounds,)*4)); reask=isinstance(rounds,tuple)
    g=np.random.default_rng(seed); out=[]; k=0; many=sum(n)+failed*len(n); common={}
    # fixed: that many groups at eight at a time, the same in every round, each with its part of every row
    groups={(c,turn):np.arange(many)%fixed if fixed else g.permutation(many)//size for c in (0,1) for turn in range(each[c,8])}
    for r,(m,b,e) in enumerate(zip(n,BASE,eff)):
        for i in range(m+failed):
            k+=1; bad=i>=m; t=b*np.exp(g.normal(0,1.)) if not bad else near*np.exp(g.normal(0,wide)); own=np.exp(g.normal(0,differ))*(heavy[1] if heavy and t>heavy[0] and not bad and (len(heavy)<3 or r in heavy[2]) else 1.)
            for cold,tog,sd in ((1,1,.22),(1,8,.23),(0,1,.125),(0,8,.23)):
                was={}
                for turn in range(each[cold,tog]):
                    for form,f in (("today",1.),("folded 2 kB",e*own)):
                        grp=int(groups[cold,turn][k-1]) if tog==8 else 0; part=shared if tog==8 else 0.; key=(cold,turn,grp,form); common.setdefault(key,g.normal(0,sd*noise*part**.5/2**.5)) if part else None; ms=t*f*np.exp(g.normal(0,sd*noise*(1-part)**.5/2**.5)+(common[key] if part else 0.)); ok=ms<LIMIT; was.setdefault(form,[]).append(ok); out.append([k,ROWS[r],str(bad).lower(),form,str(bool(cold)).lower(),tog,turn,min(ms,LIMIT),200 if ok else 503,"same",1,100,grp])
                if reask and all(was["today"]) and not any(was["folded 2 kB"]):
                    for turn in range(50,50+6-each[cold,tog]):
                        for form,f in (("today",1.),("folded 2 kB",e*own)):
                            ms=t*f*np.exp(g.normal(0,sd*noise/2**.5)); out.append([k,ROWS[r],str(bad).lower(),form,str(bool(cold)).lower(),tog,turn,min(ms,LIMIT),200 if ms<LIMIT else 503,"same",1,100,0])
    return change(out) if change else out
def run(rows,**o):
    with tempfile.NamedTemporaryFile("w",suffix=".csv",delete=False) as f: f.write("\n".join(",".join(f"{x:.2f}" if isinstance(x,float) else str(x) for x in r) for r in rows))
    try: return V.judge(V.load(f.name),LIMIT,**{"draws":6000,**o})
    finally: os.unlink(f.name)
def broken(n,fast,turns=None,ways=None):
    def c(rows):
        for r in rows:
            if r[0]==n and r[3]!="today" and (turns is None or r[6] in turns) and (ways is None or (r[4],r[5]) in ways): r[7],r[8]=(3. if fast else 15000.),500
        return rows
    return c
def asked_again(n,answers):
    def c(rows):
        rows=broken(n,True,None,(("true",1),))(rows)
        return rows+[[n,ROWS[0],"false",f,"true",1,turn,200. if ok else 3.,200 if ok else 500,"same" if ok else "none",1,1,0] for turn in (50,51,52) for f,ok in (("today",True),("folded 2 kB",answers(turn)))]
    return c
if __name__=="__main__":
    cases=[("all 15 % faster","PASSED",dict(eff=[.85]*5)),("all 15 % slower","NOT PASSED",dict(eff=[1.15]*5)),("one row 40 % slower, others 15 % faster","not passed",dict(eff=(.85,.85,.85,1.4,.85))),
      ("15 % faster, one search never answers, breaks at once, 6 rounds","NOT PASSED",dict(eff=[.85]*5,rounds=6,change=broken(10,True))),("the same with 3 rounds","OPEN",dict(eff=[.85]*5,rounds=3,change=broken(10,True))),
      ("3 rounds, never answers, asked again three times: still never","NOT PASSED",dict(eff=[.85]*5,rounds=3,change=asked_again(10,lambda turn:False))),
      ("3 rounds, never answers, asked again: answers once (its row alone counts the loss)","OPEN",dict(eff=[.85]*5,rounds=3,change=asked_again(10,lambda turn:turn==51))),
      ("15 % faster, with controls (round 99) and added searches (row 6, round 70) that break","PASSED",dict(eff=[.85]*5,change=lambda r:r+[[10,r[0][1],"false",f,"false",1,99,1.,500,"none",0,0,0] for f in ("today","folded 2 kB")]+[[900,"6 added","false",f,c,1,70,1.,500,"none",0,0,0] for f in ("today","folded 2 kB") for c in ("true","false")])),
      ("15 % faster, with another measurement's lines (five at a time, search 1001) that are ten times slower","PASSED",dict(eff=[.85]*5,change=lambda r:r+[[k,ROWS[2],"false",f,"false",5,turn,100. if f=="today" else 1000.,200,"same",1,0,0] for k in (1001,2001) for turn in range(4) for f in ("today","folded 2 kB")])),
      ("15 % faster, one search misses one answer","PASSED",dict(eff=[.85]*5,change=broken(10,True,(1,),(("true",1),)))),
      ("15 % faster, 8 searches miss half their answers, others gain some","not passed",dict(eff=[.85]*5,change=lambda r:[broken(n,True,(0,2))(r) for n in range(1,9)][-1])),
      ("15 % faster, 2 cold rounds","OPEN",dict(eff=[.85]*5,change=lambda r:[x for x in r if not(x[4]=="true" and x[5]==1 and x[6]>1)])),
      ("15 % faster, cold round 3 stopped between two forms","PASSED",dict(eff=[.85]*5,change=lambda r:[x for x in r if not(x[4]=="true" and x[5]==1 and x[6]==3 and (x[0]>50 or x[0]==50 and x[3]!="today"))])),
      ("15 % faster, cold round 3 stopped between two searches","PASSED",dict(eff=[.85]*5,change=lambda r:[x for x in r if not(x[4]=="true" and x[5]==1 and x[6]==3 and x[0]>50)]))]
    bad=0
    for what,want,o in cases[int(sys.argv[1]) if len(sys.argv)>1 else 0:]:
        r=run(made(7,**o)); ok=r["verdict"]!="PASSED" if want=="not passed" else r["verdict"]==want; bad+=not ok
        print("ok  " if ok else "BAD ",what,"->",r["verdict"],"| full rounds",list(r["full"].values()),"| left out",[(V.name(w),t) for w,t,_ in r["dropped"]],"|",(r["reasons"]+r["opened"])[:2],flush=True)
    print("FAULTS:",bad)
