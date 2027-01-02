import subprocess,re,os,tempfile,sys
G='/legion/repos/github.com/cybermonklabs/legion'; R='/legion/scratch/tmp/rq/'; H=open(R+'head').read().strip(); O=open(R+'main').read().strip(); N=sys.argv[1]; D='packages/envoy/internal/dispatch/'
def git(*a,inp=None,ok=(0,),env=None):
    r=subprocess.run(['git','-C',G,*a],input=inp,capture_output=True,env=env)
    if r.returncode not in ok: sys.exit(f'git {a[0]}: {r.stderr.decode()[:500]}')
    return r.stdout.decode()
show=lambda c,p: git('show',f'{c}:{p}')
out=git('merge-tree','--write-tree','--name-only',H,N,ok=(0,1)); T=out.split('\n')[0]
conf=sorted(set(re.findall(r'^CONFLICT \(content\).* in (\S+)$',out,re.M))|set(re.findall(r'^CONFLICT \(modify/delete\): (\S+) deleted in',out,re.M))); print(*conf,sep='\n')
fixed={}
def conflict(p,*want):
    t=show(T,p); rx=re.compile(r'^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n',re.M|re.S); found=rx.findall(t); assert len(found)==len(want),(p,len(found))
    it=iter(want); t=rx.sub(lambda m: next(it)(m[1],m[2]),t); assert '<<<<<<<' not in t; fixed[p]=t
def none(a,b):
    assert a=='' and b.count('\n')==4 and b.count('-ref-repair\t')==4,(a,b.count('\n')); return ''
conflict('packages/dispatch/e2e/acceptance/root-deletes.txt',none)
deleted=[]; extra=[]
assert set(fixed)|set(deleted)==set(conf)|set(extra),(set(conf)^set(fixed))
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(dir=R)); git('read-tree',T,env=env)
for p,t in fixed.items():
    if p.endswith('.go'):
        r=subprocess.run(['gofmt','-d'],input=t.encode(),capture_output=True); assert not r.stdout and not r.returncode,(p,r.stderr.decode()[:300],r.stdout.decode()[:600])
    b=git('hash-object','-w','--stdin',inp=t.encode()).strip(); git('update-index','--cacheinfo',f'100644,{b},{p}',env=env)
for p in deleted: git('update-index','--force-remove',p,env=env)
tree=git('write-tree',env=env).strip(); os.unlink(env['GIT_INDEX_FILE'])
msg='''Merge main into legion/INFRA-10507.ref-queues

Both sides stand. main changed the words of four entries in the list of things
to remove later, and this branch removed those four things with their entries.

Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b
Legion-Role: implementer
'''
AN,AE=git('log','-1','--format=%an%n%ae',H).strip().split('\n'); ce=dict(os.environ,GIT_AUTHOR_NAME=AN,GIT_AUTHOR_EMAIL=AE,GIT_COMMITTER_NAME=AN,GIT_COMMITTER_EMAIL=AE)
c=git('commit-tree',tree,'-p',H,'-p',N,inp=msg.encode(),env=ce).strip(); open(R+'newhead','w').write(c+'\n'); print('merge',c)
