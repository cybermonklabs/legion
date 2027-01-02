import json, subprocess, sys
repo, base, ours, theirs, out = sys.argv[1:6]
P = 'packages/envoy/natslayout/reviewed/native.json'
def text(rev): return subprocess.run(['git','-C',repo,'show',f'{rev}:{P}'],check=True,capture_output=True,text=True).stdout
def flat(x):
    if isinstance(x,dict): return '{ '+', '.join(json.dumps(k,ensure_ascii=False)+': '+flat(v) for k,v in x.items())+' }' if x else '{}'
    if isinstance(x,list): return '['+', '.join(flat(v) for v in x)+']'
    return json.dumps(x,ensure_ascii=False)
def inline(x): return not isinstance(x,dict) or not x or flat(x) in SEEN
def dump(x, ind=0, width=100, lead=0):
    pad='  '*(ind+1)
    if isinstance(x,dict) and x and inline(x) and lead+len(flat(x))+1<=width: return flat(x)
    if isinstance(x,dict):
        if not x: return '{}'
        return '{\n'+',\n'.join(pad+json.dumps(k,ensure_ascii=False)+': '+dump(v,ind+1,width,len(pad)+len(json.dumps(k))+2) for k,v in x.items())+'\n'+'  '*ind+'}'
    if isinstance(x,list):
        if all(inline(v) for v in x):
            one=flat(x)
            if lead+len(one)+1<=width or not x: return one
        return '[\n'+',\n'.join(pad+dump(v,ind+1,width,len(pad)) for v in x)+'\n'+'  '*ind+']'
    return json.dumps(x,ensure_ascii=False)
def key(v):
    if isinstance(v,dict):
        for k in ('name','stream','pattern'):
            if k in v: return (k,v[k])
        return json.dumps(v,sort_keys=True)
    return json.dumps(v)
def merge(b,o,t,path):
    if o==t or b==t: return o
    if b==o: return t
    if isinstance(o,dict) and isinstance(t,dict):
        b=b if isinstance(b,dict) else {}
        r={}
        for k in list(o)+[k for k in t if k not in o]:
            if k in o and k in t: r[k]=merge(b.get(k),o[k],t[k],path+'/'+k)
            elif k in o:
                if k in b: 
                    if o[k]!=b[k]: sys.exit(f'{path}/{k}: changed here and removed there')
                else: r[k]=o[k]
            elif k not in b: r[k]=t[k]
            elif t[k]!=b[k]: sys.exit(f'{path}/{k}: removed here and changed there')
        return r
    if isinstance(o,list) and isinstance(t,list):
        b=b if isinstance(b,list) else []
        kb,ko,kt={key(v):v for v in b},{key(v):v for v in o},{key(v):v for v in t}
        r=[]
        for v in o:
            k=key(v)
            if k in kt: r.append(merge(kb.get(k),v,kt[k],f'{path}[{k}]'))
            elif k not in kb: r.append(v)
            else: print('removed there:',path,k)
        keys=[key(v) for v in r]; prev=None
        for v in t:
            k=key(v)
            if k not in ko and k not in kb:
                i=keys.index(prev)+1 if prev in keys else len(keys)
                r.insert(i,v); keys.insert(i,k)
            elif k not in ko: print('removed here:',path,k) if v!=kb[k] else None
            prev=k
        return r
    sys.exit(f'{path}: changed on both sides: {o!r} / {t!r}')
texts={r:text(r) for r in (base,ours,theirs)}
for r,s in texts.items():
    SEEN=s
    d=dump(json.loads(s))+'\n'
    if d!=s:
        a,c=s.split('\n'),d.split('\n'); i=next(i for i,(x,y) in enumerate(zip(a,c)) if x!=y); sys.exit(f'{r}: no round trip at line {i+1}:\n{a[i]}\n{c[i]}')
m=merge(*(json.loads(texts[r]) for r in (base,ours,theirs)),'')
SEEN=texts[ours]
open(out,'w').write(dump(m)+'\n'); print('written', {k:len(v) for k,v in m.items()})
