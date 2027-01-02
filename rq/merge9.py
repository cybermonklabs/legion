import subprocess,re,os,tempfile,sys
G='/legion/repos/github.com/cybermonklabs/legion'; H=open('/legion/scratch/tmp/rq/head').read().strip(); N='d32d78ca9f3f664c7cd670bc11b1073ee9bd46f7'; D='packages/envoy/internal/dispatch/'
def git(*a,inp=None,ok=(0,),env=None):
    r=subprocess.run(['git','-C',G,*a],input=inp,capture_output=True,env=env)
    if r.returncode not in ok: sys.exit(f'git {a[0]}: {r.stderr.decode()[:500]}')
    return r.stdout.decode()
out=git('merge-tree','--write-tree','--name-only',N,H,ok=(0,1)); T=out.split('\n')[0]
conf=sorted(set(re.findall(r'^CONFLICT .* in (\S+)$',out,re.M))); print(*conf,sep='\n')
fixed={}
def conflict(p,*want):
    t=git('show',f'{T}:{p}'); rx=re.compile(r'^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n',re.M|re.S); found=rx.findall(t); assert len(found)==len(want),(p,len(found))
    it=iter(want); t=rx.sub(lambda m: next(it)(m[1],m[2]),t); assert '<<<<<<<' not in t; fixed[p]=t
def less_one(main,mine):
    o=[]
    for a,b in zip(main.splitlines(),mine.splitlines()):
        ka,kb=a.split(':')[0],b.split(':')[0]; assert ka==kb; 
        if 'SendName' in a: assert a==b; o.append(a); continue
        o.append(re.sub(r'(:\s+)(\d+)',lambda m:m[1]+str(int(m[2])-1),a,count=1))
    return '\n'.join(o)+'\n'
conflict(D+'api/tests/search/expert_press_trace_test.go',less_one)
only=lambda a,b: ''.join(l+'\n' for l in a.splitlines() if 'dispatch/refs"' not in l)
conflict(D+'docs/nohooks.go',only); conflict(D+'docs/testhooks.go',only)
conflict(D+'refs/BUILD.bazel',lambda a,b: ''.join(l+'\n' for l in a.splitlines() if '"one_source_seed.go"' not in l))
conflict(D+'refs/item_blocks.go',lambda a,b:b)
t=fixed[D+'refs/item_blocks.go']
for a,b in (('\tif i.settles() {\n','\tif i.settleForms {\n'),('func (i ItemIndexing) settles() bool { return i.settleForms || i.settleGrammar }\n\n','')):
    assert t.count(a)==1,(a,t.count(a)); t=t.replace(a,b)
fixed[D+'refs/item_blocks.go']=t
def cond(a,b):
    x='\t\tqueueSettleSourceOwed(b, r.fromKind, r.fromID, r.forms)\n'; assert a.count(x)==1
    return a.replace(x,'\t\tif r.forms {\n\t\t\tqueueSettleSourceOwed(b, r.fromKind, r.fromID)\n\t\t}\n')
conflict(D+'refs/refs.go',cond,cond)
assert sorted(fixed)==conf,(set(conf)^set(fixed))
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(dir='/legion/scratch/tmp/rq')); git('read-tree',T,env=env)
for p,t in fixed.items():
    if p.endswith('.go'):
        r=subprocess.run(['gofmt','-d'],input=t.encode(),capture_output=True); assert not r.stdout and not r.returncode,(p,r.stderr.decode()[:300],r.stdout.decode()[:600])
    b=git('hash-object','-w','--stdin',inp=t.encode()).strip(); git('update-index','--cacheinfo',f'100644,{b},{p}',env=env)
tree=git('write-tree',env=env).strip(); os.unlink(env['GIT_INDEX_FILE'])
msg='''Merge main into legion/INFRA-10507.ref-queues

main writes what a text says as the owner of the references (#21044). The
settling of refs_forms_owed stands inside those writes, and still runs only for a
text that was owed. The statement counts are those of main less the one statement
that this branch takes away.

Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b
Legion-Role: implementer
'''
print('merge',git('commit-tree',tree,'-p',H,'-p',N,inp=msg.encode()).strip())
