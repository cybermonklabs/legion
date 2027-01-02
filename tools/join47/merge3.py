"""merge3.py: join47/base3.sha = refs/scratch/main merged into join47/last.sha from the tree of join47/merge-check.txt, its conflict in processes.md solved; works in the small clone."""
import os,re,subprocess
S='/legion/scratch/tmp/edit-size.EMSQLO/'; J=S+'join47/'; C=S+'push-clone.git'; idx=J+'index.merge3'
N,E='legion-implementer[bot]','343353655+legion-implementer[bot]@users.noreply.github.com'
env=dict(os.environ,GIT_INDEX_FILE=idx,GIT_AUTHOR_NAME=N,GIT_AUTHOR_EMAIL=E,GIT_COMMITTER_NAME=N,GIT_COMMITTER_EMAIL=E)
def g(*a,data=None): return subprocess.run(['git','-C',C,*a],env=env,input=data,stdout=subprocess.PIPE,check=True).stdout.decode().strip()
X=open(J+'last.sha').read().strip(); M=g('rev-parse','refs/scratch/main'); T=open(J+'merge-check.txt').readline().strip(); f='docs/site/src/content/docs/dispatch/server/processes.md'
t=open(J+'conflict2.processes.md').read(); H=re.compile(r'^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n',re.M|re.S); assert len(H.findall(t))==1
def f2(m):
    mine=[l for l in m[1].splitlines(True) if l.startswith('Once a build that records the sizes of waiting edits has served')]; assert len(mine)==1
    b=m[2].splitlines(True); assert b[0].startswith('Do not roll Dispatch back past'); return b[0]+mine[0]+''.join(b[1:])
t=H.sub(f2,t)
if os.path.exists(idx): os.remove(idx)
g('read-tree',T); g('update-index','--cacheinfo',f"100644,{g('hash-object','-w','--stdin',data=t.encode())},{f}")
msg='Merge main into the size limit of a browser edit\n\nOmp-Session: 01a2c09a-68b8-71e6-b718-24508eef5626\nLegion-Role: implementer\n'
c=g('commit-tree',g('write-tree','--missing-ok'),'-p',X,'-p',M,'-F','-',data=msg.encode()); open(J+'base3.sha','w').write(c+'\n'); print(c)
