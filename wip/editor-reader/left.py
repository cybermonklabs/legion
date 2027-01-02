# left.py <head rows> <kinds output> : the first place where each text that is left differs, Go beside the editor
import gzip,json,sys,re
sys.path.insert(0,'x')
from judge import norm
ids=[l.split(' ',2)[1] for l in open(sys.argv[2]) if re.match(r'(diff|spread|none) ',l)]
def first(a,b,p=''):
    if a==b: return None
    ka,kb=a.get('content') or [],b.get('content') or []
    if a['type']!=b['type'] or a.get('text')!=b.get('text') or a.get('attrs')!=b.get('attrs') or a.get('marks')!=b.get('marks') or not ka or not kb: return p,a,b
    for i,(x,y) in enumerate(zip(ka,kb)):
        d=first(x,y,f"{p}/{a['type']}{i}")
        if d: return d
    return p,{'type':a['type'],'n':len(ka),'content':ka[len(kb):]},{'type':b['type'],'n':len(kb),'content':kb[len(ka):]}
want=set(ids); rows={}
hit=re.compile('|'.join('"'+re.escape(i)+'"' for i in ids))
for l in gzip.open(sys.argv[1],'rt'):
    if hit.search(l):
        r=json.loads(l)
        if r['id'] in want: rows[r['id']]=r
json.dump(list(rows.values()),open('left.json','w'))
for i in ids:
    r=rows[i]; p,a,b=first(norm(r['g']),norm(r['pm']))
    print(i,json.dumps(r['md'])[:150]); print('   at',p); print('   Go    ',json.dumps(a)[:330]); print('   editor',json.dumps(b)[:330])
