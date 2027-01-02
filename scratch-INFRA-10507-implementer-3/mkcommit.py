import subprocess,os,sys
R='/legion/workspaces/cybermonklabs/legion/infra-10507'; D='/legion/scratch/tmp/ds/'; B='f4ae16b636704341f896794835b859e792ee59fd'
kind=sys.argv[1]
env=dict(os.environ,GIT_INDEX_FILE=D+'index-'+kind)
def g(*a,i=None): return subprocess.run(['git','-C',R,*a],input=i,env=env,check=True,stdout=subprocess.PIPE).stdout.decode().strip()
if os.path.exists(D+'index-'+kind): os.remove(D+'index-'+kind)
g('read-tree',open(D+'tree0').read().split()[0])
put={}
for d,_,fs in os.walk(D+'f'):
    for f in fs: put[os.path.relpath(os.path.join(d,f),D+'f')]=os.path.join(d,f)
C='packages/daemon/cmd/migration-rollback-check/'; M='packages/daemon/internal/store/migrations/20270102031700_decisions_step_gone.up.sql'
put[C+'rollback_test.go']=D+'rollback_test.go'
put['packages/daemon/.changes/unreleased/decisions-step-gone-Changed-20270102-031700.yaml']=D+'frag.yaml'
open(D+'c/CONTRIBUTING.md','w').write(g('show',B+':CONTRIBUTING.md')+'\n')
subprocess.run([sys.executable,'-I',D+'contrib.py',D+'c'],check=True)
put['CONTRIBUTING.md']=D+'c/CONTRIBUTING.md'
if kind=='red': put[C+'accepted.go']=D+'red.go'; put[M]=D+'oldmig.sql'
else: put[C+'accepted.go']=D+'a2.go'; put[C+'main.go']=D+'m.go'
paths=sorted(put)
hs=g('hash-object','-w','--no-filters','--stdin-paths',i='\n'.join(put[p] for p in paths).encode()).split()
g('update-index','--index-info',i=''.join(f'100644 {h}\t{p}\n' for h,p in zip(hs,paths)).encode())
t=g('write-tree')
c=g('-c','user.name=legion-implementer','-c','user.email=legion@localhost','commit-tree',t,'-p',B,'-m',f'scratch: {kind} of INFRA-10507 daemon-step')
open(D+kind+'.commit','w').write(c+'\n'); print(kind,c)
