"""uniq.py <rows.jsonl> <out.jsonl>: gives each typed block an id of its own, in `w` and in the document `pm`, since Go refuses two blocks of one id"""
import json,re,sys
def walk(n,c):
    a=n.get('attrs') or {}
    for k in ('blockId','id'):
        if a.get(k)=='b-1': c[0]+=1; a[k]='b-%d'%c[0]
    for x in n.get('content') or []: walk(x,c)
odd=0
with open(sys.argv[2],'w') as out:
    for l in open(sys.argv[1]):
        r=json.loads(l); n=[0]; m=[0]
        def own(_): n[0]+=1; return '{#b-%d'%n[0]
        r['w']=re.sub(r'\{#b-1(?![0-9A-Za-z-])',own,r['w'])
        if r.get('pm'): walk(r['pm'],m); odd+=m[0]!=n[0]
        out.write(json.dumps(r)+'\n')
print('rows whose text and document count other ids:',odd,file=sys.stderr)
