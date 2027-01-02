"""fixes.py diff|commit <base file> <message file> <out file>: what fix-tree holds beside the commit in <base file>; commit writes it as a child of that commit."""
import os,subprocess,sys
S='/legion/scratch/tmp/edit-size.EMSQLO/'; C=S+'push-clone.git'; F=S+'fix-tree/'
N,E='legion-implementer[bot]','343353655+legion-implementer[bot]@users.noreply.github.com'
idx=S+'join47/index.fixes'
env=dict(os.environ,GIT_INDEX_FILE=idx,GIT_AUTHOR_NAME=N,GIT_AUTHOR_EMAIL=E,GIT_COMMITTER_NAME=N,GIT_COMMITTER_EMAIL=E)
def g(*a,data=None): return subprocess.run(['git','-C',C,*a],env=env,input=data,stdout=subprocess.PIPE,check=True).stdout.decode()
base=open(S+sys.argv[2]).read().strip()
have={}
for line in g('ls-tree','-r',base,'--','packages/envoy/internal/dispatch/docs','packages/envoy/internal/dispatch/pmdoc','packages/dispatch/web/src/features','packages/proof-editor/src','packages/envoy/.changes/unreleased','docs/site/src/content/docs/dispatch/server/processes.md').splitlines():
    meta,path=line.split('\t'); have[path]=meta.split()
paths=subprocess.run(['find','packages','docs','-type','f','-newermt','2027-01-02 04:56:00 UTC'],cwd=F,stdout=subprocess.PIPE,check=True).stdout.decode().split()
hashes=g('hash-object','-w','--stdin-paths',data='\n'.join(F+p for p in paths).encode()).split()
changed=[(p,h) for p,h in zip(paths,hashes) if p not in have or have[p][2]!=h]
if os.path.exists(idx): os.remove(idx)
g('read-tree',base)
for p,h in changed: g('update-index','--add','--cacheinfo',f"{have[p][0] if p in have else '100644'},{h},{p}")
if sys.argv[1]=='diff':
    print(subprocess.run(['git','-C',C,'diff','--cached','--no-renames',base],env=env,stdout=subprocess.PIPE).stdout.decode())
else:
    c=g('commit-tree',g('write-tree','--missing-ok').strip(),'-p',base,'-F','-',data=open(S+sys.argv[3]).read().encode()).strip()
    open(S+sys.argv[4],'w').write(c+'\n'); print(c); print(g('diff','--no-renames','--stat',base,c))
