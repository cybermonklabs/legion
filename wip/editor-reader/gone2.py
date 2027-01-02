# gone2.py <head rows> <base rows> : each text whose page text read back in the editor at the base and does not at the head, with what Go reads there
import gzip,json,sys,collections
sys.path.insert(0,'x')
from judge import same
c=collections.Counter(); out=[]
op=lambda p: gzip.open(p,'rt')
for a,b in zip(op(sys.argv[1]),op(sys.argv[2])):
    if a==b: continue
    h,o=json.loads(a),json.loads(b)
    assert h['id']==o['id']
    if not h.get('g') or not h.get('pm') or not o.get('pm'): continue
    f=lambda r,x,y: same(r[x],r[y]) if r.get(y) else 'none'
    hb,ob=f(h,'pm','wback'),f(o,'pm','wback')
    if hb==ob: continue
    c[(f'editor back {ob}->{hb}', f"read {f(o,'g','pm')}->{f(h,'g','pm')}", 'page text '+('same' if h.get('w')==o.get('w') else 'other'))]+=1
    if ob=='same': out.append((h,o))
for k,v in c.most_common(): print(v,k)
with open('gone.jsonl','w') as f:
    for h,o in out: f.write(json.dumps([h,o])+'\n')
print(sorted(out[0][0].keys()) if out else None)
