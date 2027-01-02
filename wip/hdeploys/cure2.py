"""cure2.py : the references to package api's bare registration that the cure's commit still holds, calls and values, converted where a test serves with them."""
import os,re,subprocess,sys,tempfile
H='/legion/scratch/tmp/i10462/f/hdeploys/'; head=open(H+'cure.head').read().strip()
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(prefix='hdeploys-c2-',dir='/tmp'))
def g(*a,inp=None,ok=(0,)):
    r=subprocess.run(['git','-C','/legion/scratch/tmp/i10462/clone1',*a],capture_output=True,text=True,input=inp,env=env)
    if r.returncode not in ok: sys.exit(f'git {a[:3]}: {r.stderr[:400]}')
    return r.stdout
KEEP=('requests/server_background_test.go','rest/split_readers_test.go','testserver/read_only_token.go','app/bridge_testhooks.go','app/table_testhooks.go','app/compose.go')
API='\t"github.com/sjawhar/envoy/internal/dispatch/api"\n'; APP='\t"github.com/sjawhar/envoy/internal/dispatch/app"\n'
left={}
for l in g('grep','-nE',r'\bapi\.Register(ForTest|WithForTest)?\b',head,'--','packages/envoy/*.go',ok=(0,1)).splitlines():
    _,f,n,text=l.split(':',3)
    if 'internal/dispatch' not in f and 'cmd/dispatch' not in f: continue
    print(f.replace('packages/envoy/',''),n,text.strip()[:150]); left.setdefault(f,[]).append(text)
g('read-tree',head); dirs=set()
for f in left:
    if f.endswith(KEEP): continue
    t=old=g('show',f'{head}:{f}')
    t='\n'.join(l if l.lstrip().startswith('//') or re.search(r'"[^"]*api\.Register[^"]*"',l) else re.sub(r'\bapi\.Register\b','app.MountAPI',re.sub(r'\bapi\.RegisterForTest\b','app.MountForTest',l)) for l in t.split('\n'))
    if t==old: continue
    body=t.split('\n)\n',1)[1]; bare=re.sub(r'(?m)//.*$','',re.sub(r'"(?:[^"\\\n]|\\.)*"','""',body))
    if not re.search(r'(?<![\w.])api\.',bare): t=t.replace(API,'',1)
    if APP not in t:
        lines=t.split('\n'); at=[i for i,l in enumerate(lines[:80]) if re.match(r'\t"github.com/sjawhar/envoy/internal/dispatch/',l) and l<APP.rstrip('\n')]
        if not at: at=[i for i,l in enumerate(lines[:80]) if re.match(r'\t"github.com/sjawhar/envoy/',l) and l<APP.rstrip('\n')]
        lines.insert(at[-1]+1,APP.rstrip('\n')); t='\n'.join(lines)
    r=subprocess.run(['gofmt','-d'],input=t,capture_output=True,text=True); print('CONVERTED',f,'gofmt',r.returncode,r.stdout[:200])
    g('update-index','--cacheinfo','100644,%s,%s'%(g('hash-object','-w','--stdin',inp=t).strip(),f)); dirs.add(f.rsplit('/',1)[0])
for d in sorted(dirs):
    b=g('show',f'{head}:{d}/BUILD.bazel'); print(d,'BUILD names app',b.count('"//packages/envoy/internal/dispatch/app"'),'api',b.count('"//packages/envoy/internal/dispatch/api"'))
n=g('commit-tree',g('write-tree').strip(),'-p',g('rev-parse',head+'^').strip(),'-m','scratch: the tests mount the modules (47d576002cee, and the tests that it has not), for test runs alone').strip(); os.remove(env['GIT_INDEX_FILE'])
open(H+'cure.head','w').write(n+'\n'); print('cure',n)
