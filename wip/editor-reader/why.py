import json,sys
sys.path.insert(0,'../probe/repair-probe')
from judge import norm
def first(a,b,p=""):
    if type(a)!=type(b): return p,a,b
    if isinstance(a,dict):
        for k in sorted(set(a)|set(b)):
            if a.get(k)!=b.get(k): return first(a.get(k),b.get(k),p+"/"+k) 
    elif isinstance(a,list):
        for i in range(max(len(a),len(b))):
            x=a[i] if i<len(a) else None; y=b[i] if i<len(b) else None
            if x!=y: return first(x,y,p+f"[{i}]")
    return p,a,b
n=int(sys.argv[1])
for l in open(sys.argv[2]):
    r=json.loads(l)
    if not r.get('g') or not r.get('pm') or norm(r['g'])==norm(r['pm']): continue
    p,a,b=first(norm(r['g']),norm(r['pm']))
    print(r['id'],"G",json.dumps(a)[:170],"| E",json.dumps(b)[:170]); n-=1
    if n==0: break
