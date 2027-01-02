import os,re,subprocess,collections
W=os.environ['LEGION_WORKSPACE']
src=open('/legion/scratch/tmp/review-10507/save/pairs.py').read(); P=eval(re.search(r'^P=(\{.*\})$',src,re.M)[1])
TOK=re.compile(r'/api/v[12]/[A-Za-z0-9_{}/.-]{4,}|[A-Za-z_][A-Za-z0-9_]{6,}')
E=dict(os.environ,GIT_CONFIG_COUNT='2',GIT_CONFIG_KEY_0='core.packedGitLimit',GIT_CONFIG_VALUE_0='64m',GIT_CONFIG_KEY_1='core.deltaBaseCacheLimit',GIT_CONFIG_VALUE_1='16m')
gone={}; add={}
for p,(a,b) in P.items():
    mi=set(); pl=collections.defaultdict(set); f=''
    pr=subprocess.Popen(['git','-C',W,'diff','--no-renames','-U0',a,b,'--','packages','dispatch','scripts','.github',':!*CHANGELOG.md',':!*/.changes/*',':!*.json',':!*/migrations/*'],stdout=subprocess.PIPE,env=E,text=True,errors='replace')
    for l in pr.stdout:
        if l.startswith('+++ '): f=l[6:].strip()
        elif l.startswith('--- '): pass
        elif l[:1]=='-': mi.update(TOK.findall(l))
        elif l[:1]=='+':
            for n in TOK.findall(l): pl[n].add(f)
    assert pr.wait()==0
    gone[p]=mi-set(pl); add[p]=pl
for p in P:
    for q in P:
        if p==q: continue
        hit=sorted(n for n in gone[p] if n in add[q])
        left=[]
        for n in hit:
            r=subprocess.run(['git','-C',W,'grep','-qwF',n,P[p][1],'--','packages/envoy/internal','packages/envoy/cmd','dispatch'],env=dict(E,GIT_CONFIG_COUNT='3',GIT_CONFIG_KEY_2='grep.threads',GIT_CONFIG_VALUE_2='1')) if len(hit)<=12 else None
            if r is None or r.returncode: left.append(n)
        print('removed by #%s, added by #%s: %d; no longer at the head of #%s: %s'%(p,q,len(hit),p,'' if len(hit)<=12 else '(not asked) ')); 
        for n in (left if len(hit)<=12 else hit): print('    ',n,'|',' ; '.join(sorted(x.replace('packages/envoy/internal/dispatch/','~/') for x in add[q][n])[:3]),flush=True)
