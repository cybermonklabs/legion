"""rule60.py <before.go> <now.go>: the page's text and Go's answer before and now, for the grid"""
import json,sys,collections
def sh(n):
    if n['type']=='text': return json.dumps(n['text'])
    c=[x for x in n.get('content') or []]
    if n['type']=='list_item':
        f=next((i for i,x in enumerate(c) if x['type']!='paragraph' or x.get('content')),None); c=c[:1] if f is None else c[f:] if c[f]['type']=='paragraph' else c
    return n['type']+str((n.get('attrs') or {}).get('checked') or '')+'('+','.join(map(sh,c))+')'
def state(r):
    page='page right' if sh(r['wback'])==sh(r['pm']) else 'PAGE WRONG'
    e=r.get('gewwriteerr') or r.get('gewerr')
    return page+', '+('Go refuses' if e else 'Go right' if sh(r['gew'])==sh(r['pm']) else 'Go WRONG')
c=collections.Counter(); ex={}; keep=collections.Counter()
for x,y in zip(open(sys.argv[1]),open(sys.argv[2]),strict=True):
    a,b=json.loads(x),json.loads(y); kind=a['id'].split('|')[0]; k=(kind,state(a),state(b),'same bytes' if a['w']==b['w'] else 'OTHER BYTES'); c[k]+=1
    if k not in ex or len(a['w'])<len(ex[k][1]): ex[k]=(a['id'],a['w'],b['w'])
for k,n in sorted(c.items()): print(n,*k,sep=' | '); print('       ',*map(json.dumps,ex[k]))
