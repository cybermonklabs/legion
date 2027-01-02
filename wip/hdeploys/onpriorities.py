"""onpriorities.py <base> : the deploys as one commit on a base that holds the priorities' operations; lists that both sides extended take both lines."""
import os,re,subprocess,sys,tempfile
base=sys.argv[1]; H='/legion/scratch/tmp/i10462/f/hdeploys'; P='packages/envoy/internal/dispatch'
OLD,OWN='acc2491f06ae3ed61eaf7c33bf73dbe4b011fa40','b7b4b9dd41484265c5cee5eab6763c205440a557'
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(prefix='hdeploys-op-',dir='/tmp'))
def g(*a,inp=None,ok=(0,)):
    r=subprocess.run(['git','-C','/legion/scratch/tmp/i10462/clone1',*a],capture_output=True,text=True,input=inp,env=env)
    if r.returncode not in ok: sys.exit(f'git {a[:3]}: {r.stderr[:500]}')
    return r.stdout
out=g('merge-tree','--write-tree','--name-only','--no-messages','--merge-base='+OLD,base,OWN,ok=(0,1)).split('\n')
tree,conflicts=out[0],[l for l in out[1:] if l]
g('read-tree',tree)
def both(text,order):
    def one(m):
        lines=m[1].split('\n')[:-1]+[l for l in m[2].split('\n')[:-1] if l not in m[1].split('\n')]
        return '\n'.join(sorted(lines) if order else lines)+'\n'
    return re.sub(r'(?ms)^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n',one,text)
for f in conflicts:
    t=g('show',f'{tree}:{f}')
    if f==P+'/app/humadoc/sets.go':
        t=g('show',f'{base}:{f}')
        for a,b in (('import (\n','import (\n\t"github.com/sjawhar/envoy/dispatchops/deploys"\n'),('[]*routing.Set{priorities.Operations}','[]*routing.Set{deploys.Operations, priorities.Operations}')):
            if t.count(a)!=1: sys.exit(f'{f}: {a}')
            t=t.replace(a,b)
    elif f.endswith(('.bazel','.txt','/modules.go')): t=both(t,not f.endswith('modules.go'))
    else: sys.exit('no rule for '+f)
    if '<<<<<<<' in t: sys.exit('left: '+f)
    if f.endswith('.bazel'):
        held=set(g('ls-tree','--name-only',tree,f.rsplit('/',1)[0]+'/').split('\n'))
        t=''.join(l for l in t.splitlines(True) if not (m:=re.match(r'\s+"([^"/:]+_test\.go)",$',l.rstrip('\n'))) or f.rsplit('/',1)[0]+'/'+m[1] in held)
    g('update-index','--cacheinfo','100644,%s,%s'%(g('hash-object','-w','--stdin',inp=t).strip(),f))
    print('#####',f); print(g('diff',f'{base}:{f}',g('hash-object','-w','--stdin',inp=t).strip()).split('@@',1)[-1])
n=g('commit-tree',g('write-tree').strip(),'-p',base,'-F',H+'/m-policy.txt').strip(); os.remove(env['GIT_INDEX_FILE'])
open(H+'/deploys.head','w').write(n+'\n'); print('new',n); print(g('diff','--stat=130',base,n))
