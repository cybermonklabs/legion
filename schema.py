# schema.py <clone> METHOD /api/v2/path : query keys, body fields, answer fields (2 levels)
import json,sys
from urllib.parse import quote
root,m,p=sys.argv[1:4]; d=root+'/packages/contracts/schemas/dispatch-openapi-v2/'
o=json.load(open(d+'paths/'+quote(p,safe='')+'.json'))[m.lower()]
def ref(s):
    while '$ref' in s: s=json.load(open(d+'components/schemas/'+s['$ref'].split('/')[-1]+'.json'))
    return s
def fields(s,depth=2):
    s=ref(s)
    for k in('anyOf','oneOf','allOf'):
        if k in s:
            r=[fields(x,depth) for x in s[k] if x.get('type')!='null']; 
            return r[0] if len(r)==1 else {k:r}
    if 'items' in s: return [fields(s['items'],depth)]
    if 'properties' in s:
        req=set(s.get('required',[]))
        return {k+('*' if k in req else ''):(fields(v,depth-1) if depth>0 else '…') for k,v in s['properties'].items()}
    return s.get('type') or s.get('enum')
print('QUERY',[(a.get('name'),(a.get('description') or '')[:90]) for a in o.get('parameters',[]) if a.get('in')=='query'])
b=o.get('requestBody')
if b: 
    for c,v in b['content'].items(): print('BODY',c,json.dumps(fields(v['schema'],1))[:1500])
for c,r in o['responses'].items():
    if c<'300':
        for t,v in (r.get('content') or {}).items(): print(c,t,json.dumps(fields(v['schema'],3))[:2600])
