"""activate.py: the second pull request as one child of join47/final.sha; writes join47/activate.sha."""
import subprocess, os, pathlib, shutil
S='/legion/scratch/tmp/edit-size.EMSQLO/'; J=S+'join47/'; G='/legion/repos/github.com/cybermonklabs/legion/.git'; idx=J+'index.activate'; T=pathlib.Path(J+'activate-tree')
N,E='legion-implementer[bot]','343353655+legion-implementer[bot]@users.noreply.github.com'
env=dict(os.environ,GIT_INDEX_FILE=idx,GIT_AUTHOR_NAME=N,GIT_AUTHOR_EMAIL=E,GIT_COMMITTER_NAME=N,GIT_COMMITTER_EMAIL=E); env.pop('GIT_NO_LAZY_FETCH',None)
def g(*a,data=None): return subprocess.run(['git','--git-dir='+G,*a],env=env,input=data,capture_output=True,check=True).stdout
k=open(J+'next.sha').read().strip(); D='packages/envoy/internal/dispatch/docs/'
P,F,M,B=D+'page_update_size.go','packages/envoy/.changes/unreleased/waiting-edit-size-Changed-20261231-120000.yaml',D+'two_process_measure_test.go','packages/dispatch/e2e/edit-size.e2e.ts'; V=D+'service_test.go'; U=D+'settlement_credit_test.go'
if T.exists(): shutil.rmtree(T)
for f in (P,F,M,B,V,U): (T/f).parent.mkdir(parents=True,exist_ok=True)
for f in (P,B,V,U): (T/f).write_bytes(g('show',f'{k}:{f}'))
(T/'two.go.in').write_bytes(g('show',f'{k}:{M}'))
subprocess.run(['python3','-I',S+'activation.py',str(T)],check=True)
subprocess.run(['python3','-I',J+'resent.py',str(T/'two.go.in'),str(T/M)],check=True)
for f in (V,U):
    v=(T/f).read_text(); assert v.count('	service.recordsMessageFacts = true\n')==1,f; (T/f).write_text(v.replace('	service.recordsMessageFacts = true\n',''))
t=(T/B).read_text(); assert 'a paste sent before the server answers' not in t
(T/B).write_text(t.rstrip('\n')+'\n\n'+open(J+'letters.ts.txt').read().strip('\n')+'\n')
if os.path.exists(idx): os.remove(idx)
g('read-tree',k)
for f in (P,F,M,B,V,U):
    b=g('hash-object','-w','--stdin',data=(T/f).read_bytes()).decode().strip(); g('update-index','--add','--cacheinfo',f'100644,{b},{f}')
tree=g('write-tree','--missing-ok').decode().strip()
msg='feat(dispatch): hold an edit that waited to the size limit of a document\n\nOmp-Session: 01a2c09a-68b8-71e6-b718-24508eef5626\nLegion-Role: implementer\n'
c=g('commit-tree',tree,'-p',k,'-F','-',data=msg.encode()).decode().strip(); open(J+'activate.sha','w').write(c+'\n'); print(c); print(g('diff','--stat',k,c).decode())
