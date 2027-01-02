import json,sys,collections
sys.path.insert(0,'../probe/repair-probe')
from judge import same
c=collections.Counter(); bad=[]
for p in sys.argv[2:]:
  for l in open(p):
    r=json.loads(l); s=same(r.get('g'),r.get('pm')) 
    if r.get('g') and not r.get('pm'): s='editor refuses'
    c[s]+=1
    if s not in('same','none'): bad.append((len(r['md']),s,r['id'],r['md'],r.get('err')))
print(c)
bad.sort()
for b in bad[:int(sys.argv[1])]: print(b[1],b[2],json.dumps(b[3])[:300],b[4] or '')
