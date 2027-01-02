import json,os,subprocess,sys
sys.path.insert(0,'../probe/repair-probe')
from judge import norm
def notitle(x):
    if isinstance(x,dict): return {k:notitle(v) for k,v in x.items() if k not in("title","linkTitle")}
    if isinstance(x,list): return [notitle(v) for v in x]
    return x
def bad(r):
    if not r.get('g') or not r.get('pm'): return False
    return notitle(norm(r['g']))!=notitle(norm(r['pm']))
def run(ts):
    with open("s.in","w") as f:
        for i,t in enumerate(ts): f.write(json.dumps({"id":str(i),"md":t})+"\n")
    subprocess.run(["bash","../probe/repair-probe/run.sh",os.environ["C"],"headless","s.in","s.out"],check=True)
    return [t for t,r in zip(ts,map(json.loads,open("s.out"))) if bad(r)]
def variants(t,mode):
    ls=t.split("\n")
    if mode=="l":
        for n in (8,4,2,1):
            for i in range(0,len(ls)): yield "\n".join(ls[:i]+ls[i+n:])
    else:
        for n in (8,4,2,1):
            for i in range(0,len(t),max(1,n)): yield t[:i]+t[i+n:]
if __name__=="__main__":
    rows=[json.loads(l) for p in sys.argv[1:] for l in open(p)]
    cur=[r['md'].replace("\r\n","\n").replace("\r","\n") for r in rows if bad(r)]
    print(len(cur),"differ without titles")
    for rnd in range(14):
        mode="l" if rnd<5 else "c"
        allv=list(dict.fromkeys(v for t in cur for v in variants(t,mode)))[:4000]
        good=set()
        for i in range(0,len(allv),900): good|=set(run(allv[i:i+900]))
        new=[]
        for t in cur:
            g=[v for v in variants(t,mode) if v in good]
            new.append(min(g,key=len) if g else t)
        if new==cur and mode=="c": break
        cur=list(dict.fromkeys(new))
        print(rnd,sum(map(len,cur)),flush=True)
        with open("shr.state","w") as f:
            for i,t in enumerate(cur): f.write(json.dumps({"id":str(i),"md":t})+"\n")
    for t in cur: print(json.dumps(t))
