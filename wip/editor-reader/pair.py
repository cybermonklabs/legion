# pair.py <head rows> <base rows> : judge.py's counts over rows too large for memory: both files hold the same texts in the same order
import collections,gzip,json,sys
sys.path[:0]=['x','.']
from judge import judge,norm
from kinds import refused_ask
op=lambda p: (gzip.open if p.endswith('.gz') else open)(p,'rt')
head,base=collections.Counter(),collections.Counter(); alike=changed=stored=texts=0; out=[]
def count(c,r):
    j=judge(r)
    if j is None: c['refused by the server']+=1; return j
    if refused_ask(r['g']): c['refused for an ask']+=1
    elif j['read']!='same': c['stored, read: '+j['read']]+=1
    for k,v in j.items():
        if v!='same': c[k+': '+v]+=1
    return j
for a,b in zip(op(sys.argv[1]),op(sys.argv[2]),strict=True):
    h,o=json.loads(a),json.loads(b); assert h['id']==o['id']; texts+=1
    jh,jo=count(head,h),count(base,o)
    if jo and all(v=='same' for v in jo.values()):
        alike+=1
        if h.get('w')!=o.get('w') or h.get('gw')!=o.get('gw') or norm(h['pm'])!=norm(o['pm']) or norm(h['g'])!=norm(o['g']):
            changed+=1; out.append(('changed',h['id'],h['md']))
    if (jh is None)!=(jo is None): stored+=1; out.append(('stored at one side',h['id'],h['md']))
    if jh and jh['read']!='same' and not refused_ask(h['g']): out.append(('left '+jh['read'],h['id'],h['md']))
print(texts,'texts'); 
for k in sorted(head|base): print(f'{base[k]:7} {head[k]:7} {k}')
print(alike,'alike at the base'); print(changed,'of them changed'); print(stored,'stored at one side only')
for k,i,m in out: print(k,i,json.dumps(m)[:260])
