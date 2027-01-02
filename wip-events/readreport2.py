import json,sys,re,collections
r=json.load(open(sys.argv[1]+'/report.json'))
A=('GET /api/v2/events','GET /api/v2/events/pages')
D=r['differences']; c=collections.Counter(); gone=collections.Counter(); rest=collections.OrderedDict(); other=collections.Counter()
for x in D:
    w=re.sub(r'/\d+(?=/|$)','/*',x['where'].split(' (')[0])
    if x.get('route') in A and not x.get('setup'):
        c[(x['route'],w)]+=1
        if x['head']=='(absent)': gone[(x['route'],w)]+=1
        if w not in('body /items/*/question_document','body /next'): rest.setdefault((x['request'],x['world'],x.get('caller'),x['target']),[]).append((x['where'],x['base'][:150],x['head'][:150]))
    else: other[(x.get('route') if w.startswith(('body','status','header')) else '(any)', w if not w.startswith('body /paths') else 'body /paths/..events')]+=1
print('ADDRESS'); [print(' ',n,*k) for k,n in sorted(c.items())]
print('GONE AT HEAD'); [print(' ',n,*k) for k,n in sorted(gone.items())]
print('OTHER ROUTES'); [print(' ',n,*k) for k,n in sorted(other.items(),key=str)]
seen=set()
for k,v in rest.items():
    s=(k[3],k[2])
    if s in seen: continue
    seen.add(s); print('REQ',*k)
    for y in v: print('    ',*y)
