"""cure.py <base> <head of INFRA-10590's branch> : that branch's tests on a base, as one scratch commit for test runs alone."""
import os,re,subprocess,sys,tempfile
base,cure=sys.argv[1:3]; H='/legion/scratch/tmp/i10462/f/hdeploys'
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(prefix='hdeploys-cure-',dir='/tmp'))
def g(*a,inp=None,ok=(0,)):
    r=subprocess.run(['git','-C','/legion/scratch/tmp/i10462/clone1',*a],capture_output=True,text=True,input=inp,env=env)
    if r.returncode not in ok: sys.exit(f'git {a[:3]}: {r.stderr[:500]}')
    return r.stdout
out=g('merge-tree','--write-tree','--name-only','--no-messages',base,cure,ok=(0,1)).split('\n')
tree,conflicts=out[0],[l for l in out[1:] if l]; g('read-tree',tree)
MARK=re.compile(r'(?ms)^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n')
API=re.compile(r'\s+"(?://packages/envoy|github\.com/sjawhar/envoy)/internal/dispatch/api",?\n'); ROLES='envoy/internal/dispatch/roles"'
def join(m):
    if not re.search(r'^\s+"',m[1]): return m[1]
    lines=[l for l in m[1].splitlines(True) if not API.fullmatch(l)]
    return ''.join(sorted(set(lines+[l for l in m[2].splitlines(True) if ROLES not in l])))
for f in conflicts:
    t=MARK.sub(join,g('show',f'{tree}:{f}'))
    if f.endswith('.go'):
        body=t.split('\n)\n',1)[1]; uses=bool(re.search(r'(?<![\w.])api\.[A-Z]',re.sub(r'"(?:[^"\\\n]|\\.)*"','""',body))); imports='"github.com/sjawhar/envoy/internal/dispatch/api"' in t
        r=subprocess.run(['gofmt','-d'],input=t,capture_output=True,text=True)
        print(f.rsplit('/',1)[1],'api used',uses,'imported',imports,'app',t.count('envoy/internal/dispatch/app"'),'gofmt',r.returncode,len(r.stdout))
        if uses!=imports: print('   MISMATCH')
    g('update-index','--add','--cacheinfo','100644,%s,%s'%(g('hash-object','-w','--stdin',inp=t).strip(),f))
n=g('commit-tree',g('write-tree').strip(),'-p',base,'-m',f'scratch: the tests mount the modules ({cure[:12]}), for test runs alone').strip(); os.remove(env['GIT_INDEX_FILE'])
open(H+'/cure.head','w').write(n+'\n'); print('new',n)
print(g('grep','-nE',r'\bapi\.Register(ForTest|WithForTest)?\(',n,'--','packages/envoy/internal/dispatch','packages/envoy/cmd/dispatch',ok=(0,1)).replace(n+':',''))
