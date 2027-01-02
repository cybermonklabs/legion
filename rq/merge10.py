import subprocess,re,os,tempfile,sys
G='/legion/repos/github.com/cybermonklabs/legion'; R='/legion/scratch/tmp/rq/'; H=open(R+'head').read().strip(); O=open(R+'main').read().strip(); N=sys.argv[1]; D='packages/envoy/internal/dispatch/'
def git(*a,inp=None,ok=(0,),env=None):
    r=subprocess.run(['git','-C',G,*a],input=inp,capture_output=True,env=env)
    if r.returncode not in ok: sys.exit(f'git {a[0]}: {r.stderr.decode()[:500]}')
    return r.stdout.decode()
show=lambda c,p: git('show',f'{c}:{p}')
out=git('merge-tree','--write-tree','--name-only',H,N,ok=(0,1)); T=out.split('\n')[0]
conf=sorted(set(re.findall(r'^CONFLICT .* in (\S+)$',out,re.M))); print(*conf,sep='\n')
fixed={}
def conflict(p,*want):
    t=show(T,p); rx=re.compile(r'^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n',re.M|re.S); found=rx.findall(t); assert len(found)==len(want),(p,len(found))
    it=iter(want); t=rx.sub(lambda m: next(it)(m[1],m[2]),t); assert '<<<<<<<' not in t; fixed[p]=t
def mine_short(a,b):
    assert a=='\tconst when = "after the previous build\'s own write"\n',a; return a
conflict('packages/envoy/cmd/dispatch/twobuild_typed_nodes_test.go',mine_short)
conflict(D+'docs/window_membership_repair_test.go',lambda a,b: a+'\t}\n'+b)
def neither(a,b):
    assert a.count('\n')==1 and 'record_project_made_private' in a and b.count('\n')==2 and b.count('refs_decisions_forms_owe_inserted_')==2,(a,b); return ''
conflict(D+'store/sqlfunctions_generated.go',neither)
p=D+'store/testdata/lock_form_migrations.txt'
o,m,h=(show(c,p).split('\n') for c in (O,N,H)); gone=[l for l in o if l not in h]; assert not gone,gone
body=[l for l in m if l and not l.startswith('#')]; assert body==sorted(body)
i=next(k for k,l in enumerate(m) if l and not l.startswith('#')); mine=[l for l in h if l and l not in o]; print('my lines of the lock list:',len(mine))
fixed[p]='\n'.join(m[:i]+sorted(set(body)|set(mine))+[''])
assert sorted(fixed)==conf,(set(conf)^set(fixed))
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(dir=R)); git('read-tree',T,env=env)
for p,t in fixed.items():
    if p.endswith('.go'):
        r=subprocess.run(['gofmt','-d'],input=t.encode(),capture_output=True); assert not r.stdout and not r.returncode,(p,r.stderr.decode()[:300],r.stdout.decode()[:600])
    b=git('hash-object','-w','--stdin',inp=t.encode()).strip(); git('update-index','--cacheinfo',f'100644,{b},{p}',env=env)
tree=git('write-tree',env=env).strip(); os.unlink(env['GIT_INDEX_FILE'])
msg='''Merge main into legion/INFRA-10507.ref-queues

Both sides stand. The generated list of functions leaves out the function that
main removed and the two that this branch removed. The window test gives the
older schema the column of each side.

Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b
Legion-Role: implementer
'''
AN,AE=git('log','-1','--format=%an%n%ae',H).strip().split('\n'); ce=dict(os.environ,GIT_AUTHOR_NAME=AN,GIT_AUTHOR_EMAIL=AE,GIT_COMMITTER_NAME=AN,GIT_COMMITTER_EMAIL=AE)
c=git('commit-tree',tree,'-p',H,'-p',N,inp=msg.encode(),env=ce).strip(); open(R+'newhead','w').write(c+'\n'); print('merge',c)
