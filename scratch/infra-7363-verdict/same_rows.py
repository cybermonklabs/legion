"""same_rows.py answers.csv opened.csv: do both forms find the same rows in the same order?
answers.csv: search, form (today, the folded form, or before: today's form with the older search), position, kind, id[, rank]. opened.csv: search, old versions opened, folded ones among them. No header.
A search counts as proof only if it opens a folded version and finds at least one row. Controls: in a copy, two neighbouring rows swap in one search, one row is missing in another, and one id changes in a third; each must be named."""
import csv, sys
from collections import defaultdict
def load(path):
    got=defaultdict(dict)
    for r in csv.reader(open(path)):
        if not r or not r[0].strip().isdigit(): continue
        f=r[1] if r[1] in ("today","before") else "folded"; k=(int(r[0]),f)
        if int(r[2]) in got[k]: sys.exit(f"search {r[0]}, {r[1]}: position {r[2]} stands twice")
        got[k][int(r[2])]=(r[3],r[4],r[5] if len(r)>5 else "")
    return {k:[v[i] for i in sorted(v)] for k,v in got.items()}
def compare(a,ids,x,y):
    bad=[]
    for n in ids:
        p,q=a.get((n,x),[]),a.get((n,y),[])
        if [r[:2] for r in p]!=[r[:2] for r in q]: bad.append((n,len(p),len(q),"same rows, other order" if sorted(r[:2] for r in p)==sorted(r[:2] for r in q) else "other rows"))
        elif p!=q: bad.append((n,len(p),len(q),"same rows and order, other rank"))
    return bad
a=load(sys.argv[1]); opened={int(r[0]):(int(r[1]),int(r[2])) for r in csv.reader(open(sys.argv[2])) if r and r[0].strip().isdigit()}
ids=sorted(set(opened)|{n for n,_ in a}); print(len(ids),"searches;",len({n for n,f in a if f=='today'}),"with rows in today's form,",len({n for n,f in a if f=='folded'}),"in the folded one")
proof=[n for n in ids if opened.get(n,(0,0))[1]>0 and a.get((n,"today"))]; print("open a folded version and find a row:",len(proof),"| open none:",sum(opened.get(n,(0,0))[1]==0 for n in ids),"| find nothing in either form:",sum(not a.get((n,"today")) and not a.get((n,"folded")) for n in ids),"| folded versions opened:",sum(v[1] for v in opened.values()),"| rows compared:",sum(len(a.get((n,"today"),[])) for n in ids))
for x,y in (("today","folded"),)+((("before","today"),) if any(f=="before" for _,f in a) else ()): bad=compare(a,ids,x,y); print(f"{x} against {y}:",len(bad),"searches differ",bad[:8])
long=[n for n in proof if len(a.get((n,"folded"),[]))>1]
if len(long)<3: sys.exit("too few searches for the controls")
c={k:list(v) for k,v in a.items()}; i,j,k=long[0],long[len(long)//2],long[-1]; v=c[i,"folded"]; v[0],v[1]=v[1],v[0]; c[j,"folded"].pop(); r=c[k,"folded"][-1]; c[k,"folded"][-1]=(r[0],r[1]+"x",r[2])
found={b[0] for b in compare(c,ids,"today","folded")}-{b[0] for b in compare(a,ids,"today","folded")}; print("controls (swapped, missing, changed):","all three found" if {i,j,k}<=found else f"NOT FOUND: {sorted({i,j,k}-found)}")
