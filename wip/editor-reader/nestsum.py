# nestsum.py <rows>... : where the two readings of the nests part
import json,collections,sys
sys.path[:0]=['x','.']
from judge import same
c=collections.Counter(); bad=[]
for p in sys.argv[1:]:
    for r in map(json.loads,open(p)):
        if not r.get('g'): c['refused']+=1; continue
        s=same(r['g'],r.get('pm')); c[s]+=1
        if s!='same': bad.append((r['id'].split('.'),s,r['md'],r))
print(c)
def spreads(n,o):
    a=n.get('attrs') or {}
    if n['type'] in('list_item','bullet_list','ordered_list'): o.append(('i' if n['type']=='list_item' else 'L')+('+' if a.get('spread') else '-'))
    for x in n.get('content') or []: spreads(x,o)
    return o
for dim in (0,1,2,3,4): print(collections.Counter(b[0][dim] for b in bad).most_common(20))
g=collections.defaultdict(list)
for i,s,md,r in bad: g[(s,i[3],i[0],i[1])].append((i[2]+i[4],''.join(spreads(r['g'],[])),''.join(spreads(r['pm'],[])) if r.get('pm') else None))
for k,v in sorted(g.items()): print(*k,len(v),*(' '.join(map(str,x)) for x in v[:4]),sep=' | ')
