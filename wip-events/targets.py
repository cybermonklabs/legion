"""targets.py <worktree> <sha> <api/tests package>...: every test target of a package, taken from parts.bzl as Bazel reads it."""
import json,re,subprocess,sys
w,sha=sys.argv[1:3]; P='packages/envoy/internal/dispatch/api/tests'
g=lambda *a: subprocess.run(['git','-C',w,*a],capture_output=True,text=True,check=True).stdout
s=g('show',f'{sha}:{P}/parts.bzl')
class Any:
    def __getattr__(self,n): return Any()
    def __call__(self,*a,**k): return Any()
env={'native':Any(),'json':type('J',(),{'encode':staticmethod(json.dumps),'decode':staticmethod(json.loads)}),'fail':lambda *a:sys.exit(str(a)),'struct':lambda **k:type('S',(),k)()}
def load(path,*names,**alias):
    for n in list(names)+list(alias): env[n]=Any()
env['load']=load
exec(compile(s,'parts.bzl','exec'),env)
from_one='runs shard n, from 1' in g('show',f'{sha}:bazel/go/defs.bzl')
for d in sys.argv[3:]:
    b=g('show',f'{sha}:{P}/{d}/BUILD.bazel')
    files=g('ls-tree','-r','--name-only',sha,f'{P}/{d}/').split()
    groups={f.split('/test_membership/')[1].split('/')[0] for f in files if '/test_membership/' in f}
    if any('/no_database_tests/' in f for f in files): groups.add('no_database')
    m=re.search(rf'name = "{d}_test".*?\n\)',b,re.S)
    if m:
        n=re.search(r'\bshards = (\d+)',m[0]); split=n and from_one
        if not split: print(f'//{P}/{d}:{d}_test')
        for i in range(1 if split else 2,int(n[1])+1 if n else 2): print(f'//{P}/{d}:{d}_test_shard_{i}')
    for name,part in env['_PARTS'].items():
        if any(x in groups for x in part.groups) or (part.files and any(re.search(part.files.replace('**/','').replace('*','[^/]*')+'$',f) for f in files)): print(f'//{P}/{d}:{name}')
