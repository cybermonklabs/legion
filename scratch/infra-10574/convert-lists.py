import json,os,re,sys
from urllib.parse import unquote,urlsplit
root=sys.argv[1]; fresh=sys.argv[2]; write=len(sys.argv)>3
ID=r'[0-9a-f]{8}-[0-9a-f-]{27}'
def flat(c,replies): return {**c,'replies':replies}
def convert(e):
    u=e['request']['url']; s=urlsplit(u); p=s.path
    out=None
    m=re.fullmatch(r'/api/v1/issues/([^/]+)/comments',p)
    if m and 'order=activity' in s.query:
        q='&'.join(x for x in s.query.split('&') if x!='order=activity')
        new=u[:u.index('/api/')]+f'/api/v2/issues/{m[1]}/comment-threads?{q}'
        a=json.loads(e['response']['content']['text'])
        limit=int(re.search(r'limit=(\d+)',q)[1])
        out={'items':[{**flat(t['comment'],t['replies']),'last_activity_at':t['last_activity_at']} for t in a['threads']],'total':len(a['threads'])+a['remaining'],'limit':limit,'offset':0}
    elif re.fullmatch(r'/api/v1/comments/'+ID,p):
        new=u.replace('/api/v1/','/api/v2/',1); a=json.loads(e['response']['content']['text']); out=flat(a['comment'],a['replies'])
    elif re.fullmatch(r'/api/v1/(issues|artifacts)/[^/]+/comments',p):
        new=u.replace('/api/v1/','/api/v2/',1)+('&' if s.query else '?')+'limit=5000&offset=0'; a=json.loads(e['response']['content']['text']); out={'items':a,'total':len(a),'limit':5000,'offset':0}
    elif p=='/api/v1/reference-reads':
        new=u.replace('/api/v1/','/api/v2/',1); assert 'comments' not in unquote(s.query)
    else: return False
    e['request']['url']=new
    r=e['response']; r['headers']=[h for h in r['headers'] if h['name']!='Deprecation']
    for h in r['headers']:
        if h['name']=='Link': h['value']='</api/v2/openapi>; rel="service-desc"'
    if out is not None:
        t=r['content']['text']; nl='\n' if t.endswith('\n') else ''
        t=json.dumps(out,ensure_ascii=False,separators=(',',':'))+nl
        t=t.replace('<','\\u003c').replace('>','\\u003e').replace('&','\\u0026').replace('\u2028','\\u2028').replace('\u2029','\\u2029') if '\\u003c' in r['content']['text'] or '\\u003e' in r['content']['text'] or '\\u0026' in r['content']['text'] else t
        r['content']['text']=t; r['content']['size']=len(t.encode())
    return True
def mask(x):
    x=re.sub(ID,'X',x); x=re.sub(r'20\d\d-\d\d-\d\dT[\d:.]+Z','TIME',x); x=re.sub(r'127\.0\.0\.1:\d+|localhost:\d+','HOST',x); return x
def canon(t):
    try: v=json.loads(t)
    except ValueError: return t
    return re.sub(r'"opened_event_id": ?\d+','"opened_event_id":N',json.dumps(v,sort_keys=True,separators=(',',':'),ensure_ascii=False))
def shape(e):
    return (mask(re.sub(r'https?://[^/]+','',e['request']['url'])),e['response']['status'],mask(canon(e['response']['content'].get('text',''))),json.dumps([[h['name'],h['value']] for h in e['response']['headers'] if h['name']!='Etag']))
n=files=0; same=0; off=[]
for b,_,fs in os.walk(root):
    for f in fs:
        if not f.endswith('.har'): continue
        p=os.path.join(b,f); raw=open(p).read(); h=json.loads(raw); hit=[e for e in h['log']['entries'] if convert(e)]
        if not hit: continue
        files+=1;n+=len(hit)
        q=os.path.join(fresh,p[len(root):].lstrip('/'))
        new={}
        for e in json.load(open(q))['log']['entries']: new.setdefault(shape(e)[0],[]).append(shape(e))
        for e in hit:
            s=shape(e)
            if s in new.get(s[0],[]): same+=1
            else: off.append((f[:60],s,new.get(s[0],['absent'])[0]))
        if write:
            text=json.dumps(h,ensure_ascii=False,indent=2)+('\n' if raw.endswith('\n') else '')
            back=json.dumps(json.loads(raw),ensure_ascii=False,indent=2)+('\n' if raw.endswith('\n') else '')
            if back!=raw: print('FORMAT differs',f)
            open(p,'w').write(text)
print(files,'files',n,'answers; the same as the fresh recording:',same)
for f,a,b in off[:12]:
    if b=='absent': print(f,a[0],'absent'); continue
    i=next((i for i,(x,y) in enumerate(zip(a[2],b[2])) if x!=y),-1)
    print(f,a[0][:90],a[1],b[1],'headers same' if a[3]==b[3] else (a[3],b[3]),len(a[2]),len(b[2]),'\n   ',a[2][max(0,i-80):i+120],'\n   ',b[2][max(0,i-80):i+120])
