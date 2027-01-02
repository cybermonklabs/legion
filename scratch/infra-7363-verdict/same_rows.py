"""same_rows.py answers.csv opened.csv [answers-old.csv]: do both forms find the same rows in the same order, and does the newer search answer as the older one?
answers: search, form, position, kind, id, rank; the position "total" gives the total that the search reports. opened.csv: search, old versions opened, folded ones among them. No header.
A search counts as proof only if it opens a folded version and finds at least one row. Controls, on a copy: two neighbouring rows swap in one search, one row is missing in another, one id changes in a third, one total in a fourth; each must be named."""
import csv, sys
from collections import defaultdict
def load(path,age):
    got=defaultdict(dict); total={}
    for r in csv.reader(open(path)):
        if not r or not r[0].strip().isdigit(): continue
        k=(int(r[0]),age,"today" if r[1]=="today" else "folded")
        if r[2].strip()=="total": total[k]=[x for x in r[3:] if x.strip()]; got[k]; continue
        if int(r[2]) in got[k]: sys.exit(f"search {r[0]}, {r[1]}: position {r[2]} stands twice")
        got[k][int(r[2])]=(r[3],r[4],r[5] if len(r)>5 else "")
    for k,v in got.items():
        if v and sorted(v)!=list(range(min(v),min(v)+len(v))): sys.exit(f"{k}: a position is missing")
    return {k:[v[i] for i in sorted(v)] for k,v in got.items()},total
def compare(a,t,ids,x,y):
    bad=[]
    for n in ids:
        k,l=(n,*x),(n,*y)
        if k not in a or l not in a: bad.append((n,"no answer in "+str([z for z in (k,l) if z not in a]))); continue
        p,q=a[k],a[l]; rows=lambda z:[r[:2] for r in z]
        if rows(p)!=rows(q): bad.append((n,len(p),len(q),"same rows, other order" if sorted(rows(p))==sorted(rows(q)) else "other rows"))
        elif p!=q: bad.append((n,len(p),len(q),"same rows and order, other rank"))
        elif t.get(k)!=t.get(l): bad.append((n,"other total",t.get(k),t.get(l)))
    return bad
a,t=load(sys.argv[1],"new"); opened={int(r[0]):(int(r[1]),int(r[2])) for r in csv.reader(open(sys.argv[2])) if r and r[0].strip().isdigit()}
if len(sys.argv)>3: b,u=load(sys.argv[3],"old"); a.update(b); t.update(u)
T,F=("new","today"),("new","folded"); ids=sorted(set(opened)|{k[0] for k in a}); size=lambda n,x:len(a.get((n,*x),[]))
print(len(ids),"searches; lines without a count of opened versions:",sorted(set(ids)-set(opened))[:5] or "none")
proof=[n for n in ids if opened.get(n,(0,0))[1]>0 and size(n,T)]; inrow=defaultdict(lambda:[0,0])
print("open a folded version and find a row:",len(proof),"| open no folded one:",sum(opened.get(n,(0,0))[1]==0 for n in ids),"| find nothing in either form:",sum(not size(n,T) and not size(n,F) for n in ids),"| folded versions opened:",sum(v[1] for v in opened.values()),"of",sum(v[0] for v in opened.values()),"old ones | rows compared:",sum(size(n,T) for n in ids))
pairs=[("new search: today against folded",T,F)]+([("old search: today against folded",("old","today"),("old","folded")),("today's form: old against new search",("old","today"),T),("folded form: old against new search",("old","folded"),F)] if len(sys.argv)>3 else [])
for name,x,y in pairs: bad=compare(a,t,ids,x,y); print(name+":",len(bad),"searches differ",bad[:8])
long=[n for n in proof if size(n,F)>1 and t.get((n,*F))]
if len(long)<4: sys.exit("too few searches for the controls")
c={k:list(v) for k,v in a.items()}; s=dict(t); w=[long[0],long[len(long)//3],long[2*len(long)//3],long[-1]]
v=c[w[0],*F]; v[0],v[1]=v[1],v[0]; c[w[1],*F].pop(); r=c[w[2],*F][-1]; c[w[2],*F][-1]=(r[0],r[1]+"x",r[2]); s[w[3],*F]=["-1"]
found={q[0] for q in compare(c,s,ids,T,F)}-{q[0] for q in compare(a,t,ids,T,F)}; print("controls (swapped, missing, changed, other total):","all four found" if set(w)<=found else f"NOT FOUND: {sorted(set(w)-found)}")
