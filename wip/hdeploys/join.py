"""join.py <deploys|acts> <old base> <old head> <new base> : the same one commit on a newer base.

The deploys state the busy refusal that the base's row gained and what their kept answer names in their own policy."""
import os,re,subprocess,sys,tempfile
what,old,own,base=sys.argv[1:5]; H='/legion/scratch/tmp/i10462/f/hdeploys'; P='packages/envoy/internal/dispatch'
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(prefix='hdeploys-join-',dir='/tmp'))
def g(*a,inp=None,ok=(0,)):
    r=subprocess.run(['git','-C','/legion/scratch/tmp/i10462/clone1',*a],capture_output=True,text=True,input=inp,env=env)
    if r.returncode not in ok: sys.exit(f'git {a[:3]}: {r.stderr[:500]}')
    return r.stdout
out=g('merge-tree','--write-tree','--name-only','--no-messages','--merge-base='+old,base,own,ok=(0,1)).split('\n')
tree,conflicts=out[0],[l for l in out[1:] if l]
g('read-tree',tree)
def put(path,text): g('update-index','--add','--cacheinfo','100644,%s,%s'%(g('hash-object','-w','--stdin',inp=text).strip(),path))
def once(path,text,a,b):
    if text.count(a)!=1: sys.exit(f'{path}: {text.count(a)} of {a[:90]!r}')
    return text.replace(a,b)
MARK=re.compile(r'(?ms)^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n')
D='packages/envoy/dispatchops/deploys/deploys.go'
for f in conflicts:
    t=g('show',f'{tree}:{f}')
    if f==D and what=='deploys': t=MARK.sub(lambda m: m[2],t)
    elif f==P+'/app/BUILD.bazel': t=MARK.sub(lambda m: ''.join(sorted(set((m[1]+m[2]).splitlines(True)))),t)
    else: sys.exit('no rule for '+f)
    if '<<<<<<<' in t: sys.exit('left: '+f)
    put(f,t); print('joined',f)
if what=='deploys':
    t=g('show',':'+D)
    t=once(D,t,'\t\t\tinputInvalid,\n\t\t\t{Condition: apicode.DeployRecorderRowNotGranted','\t\t\t{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},\n\t\t\tinputInvalid,\n\t\t\t{Condition: apicode.DeployRecorderRowNotGranted')
    t=once(D,t,'\t\tDeploysScope: true,\n','\t\tDeploysScope: true,\n\t\tKeptAnswer:   routing.KeptNoProject,\n')
    put(D,t)
    K=P+'/api/usecases/request_key_sight.go'
    t=g('show',':'+K); put(K,re.sub(r'\t"POST /deploys": +routing\.KeptNoProject,\n','',once(K,t,'"POST /deploys"','"POST /deploys"')))
message={'deploys':'m-policy.txt','acts':'m-acts.txt'}[what]
n=g('commit-tree',g('write-tree').strip(),'-p',base,'-F',f'{H}/{message}').strip()
open(f'{H}/{what}.head','w').write(n+'\n'); print('new',n); print(g('diff','--stat=150',base,n))
for f in g('diff','--name-only','--diff-filter=d',base,n).split('\n'):
    if f.endswith('.go'):
        r=subprocess.run(['gofmt','-d'],input=g('show',f'{n}:{f}'),capture_output=True,text=True)
        if r.returncode or r.stdout: print('gofmt',f,(r.stdout+r.stderr)[:600])
if what=='deploys': print(g('diff',base,n,'--',P+'/api/usecases',P+'/app/BUILD.bazel')); print(g('show',n+':'+D)[:9000].split('Policy: routing.Policy{\n\t\tCaller:       ')[-1][:1500])
else: print(g('diff',base,n,'--',P+'/app/BUILD.bazel',P+'/app/modules.go',P+'/api/issues'))
os.remove(env['GIT_INDEX_FILE'])
