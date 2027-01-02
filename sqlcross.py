import os,re,sys,collections
t=sys.argv[1]; D=t+'/packages/envoy/internal/dispatch/store/'; M=D+'migrations/'
ups=sorted(f for f in os.listdir(M) if f.endswith('.up.sql')); downs=sorted(f for f in os.listdir(M) if f.endswith('.down.sql'))
base=[f for f in ups if 'baseline' in f][-1]; print('baseline',base,len(ups),'ups',len(downs),'downs')
class T(dict):
    def __missing__(self,f): return open(M+f,errors='replace').read()
txt=T()
strip=lambda s: re.sub(r'--[^\n]*','',s)
mk=collections.defaultdict(list); made=set(); gone={}
for f in ups:
    s=strip(txt[f])
    for m in re.finditer(r'(?is)create\s+(?:or\s+replace\s+)?function\s+(?:"?public"?\.)?"?([a-z_0-9]+)"?\s*\(',s): mk[m[1].lower()].append(f); gone.pop(('function',m[1].lower()),None)
    for m in re.finditer(r'(?is)\bdrop\s+(function|table|trigger)\s+(?:if\s+exists\s+)?(?:"?public"?\.)?"?([a-z_0-9]+)"?(?:\s*\([^)]*\))?(?:\s+on\s+(?:public\.)?"?([a-z_0-9]+))?',s): gone[(m[1].lower(),m[2].lower())]=f
    for m in re.finditer(r'(?is)create\s+(?:or\s+replace\s+)?(?:constraint\s+)?(table|trigger)\s+(?:if\s+not\s+exists\s+)?(?:public\.)?"?([a-z_0-9]+)',s): gone.pop((m[1].lower(),m[2].lower()),None)
w=open(D+'migrations_written_once_test.go').read()
print('== functions written by two files or more after the baseline')
for n,fs in sorted(mk.items()):
    late=[f for f in fs if f>base]
    if len(fs)>1 and late:
        ok=('function %s"'%n in w) or all(('"%s"'%f) in w for f in late[(0 if len(fs)>len(late) else 1):])
        if not ok: print('  NOT NAMED',n,fs[-3:])
print('== dropped and not made again:',len(gone))
new=[(k,f) for k,f in gone.items() if f>='20270101045900']
pat={n:(k,f) for (k,n),f in new}
rx=re.compile(r'\b('+'|'.join(map(re.escape,sorted(pat,key=len,reverse=True)))+r')\b')
for d,ds,fs in os.walk(t):
    for f in fs:
        q=os.path.join(d,f); r=os.path.relpath(q,t)
        if r.endswith('CHANGELOG.md') or '/.changes/' in r or os.path.islink(q) or not r.endswith(('.go','.sql','.ts','.tsx','.md','.py','.sh','.txt','.yaml','.yml','.json','.tsv','.patch')) or os.path.getsize(q)>2000000: continue
        up=f.endswith('.up.sql') and '/migrations/' in r
        try: s=open(q,errors='replace').read()
        except OSError: continue
        if up: s=strip(s)
        for i,l in enumerate(s.split('\n'),1):
            for n in set(rx.findall(l)):
                if up and f<=pat[n][1]: continue
                print('  ',pat[n][0],n,'| dropped in',pat[n][1][:14],'|',r.replace('packages/envoy/internal/dispatch/','~/')+':'+str(i),l.strip()[:120])
g=open(D+'sqlfunctions_generated.go').read(); named=set(re.findall(r'"([a-z_0-9]+)":',g))
print('== in the generated lists but dropped:',sorted(n for (k,n),f in gone.items() if k=='function' and n in named))
WR=re.compile(r'(?i)\b(insert\s+into|update\s+(?:only\s+)?[a-z"]|delete\s+from)')
print('== functions made from 20270101045900 on that write, and are in no generated list')
for n,fs in sorted(mk.items()):
    if fs[-1]<'20270101045900' or ('function',n) in gone: continue
    s=strip(txt[fs[-1]]); m=re.search(r'(?is)create\s+(?:or\s+replace\s+)?function\s+(?:"?public"?\.)?"?%s"?\s*\(.*?as\s+(\$[a-z_]*\$)(.*?)\1'%n,s)
    if m and WR.search(m[2]) and n not in named: print('  ',n,fs[-1])
