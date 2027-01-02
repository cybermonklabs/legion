"""last.py: join47/last.sha = the bound of the charge test on both sides, a child of join47/head-next.sha; works in the small clone."""
import os,subprocess
S='/legion/scratch/tmp/edit-size.EMSQLO/'; J=S+'join47/'; C=S+'push-clone.git'; idx=J+'index.last'
N,E='legion-implementer[bot]','343353655+legion-implementer[bot]@users.noreply.github.com'
env=dict(os.environ,GIT_INDEX_FILE=idx,GIT_AUTHOR_NAME=N,GIT_AUTHOR_EMAIL=E,GIT_COMMITTER_NAME=N,GIT_COMMITTER_EMAIL=E)
def g(*a,data=None): return subprocess.run(['git','-C',C,*a],env=env,input=data,stdout=subprocess.PIPE,check=True).stdout.decode()
H=open(J+'head-next.sha').read().strip(); f='packages/envoy/internal/dispatch/docs/guarded_message_size_hooks_test.go'; t=g('show',f'{H}:{f}')
a="if most := want + int64(deletes)*heapPerCharacter; charge <= want-mostThatARootTakes || charge > most {"
assert t.count(a)==1; t=t.replace(a,"if most := want + mostThatARootTakes + int64(deletes)*heapPerCharacter; charge <= want-mostThatARootTakes || charge > most {")
if os.path.exists(idx): os.remove(idx)
g('read-tree',H); g('update-index','--cacheinfo',f"100644,{g('hash-object','-w','--stdin',data=t.encode()).strip()},{f}")
msg='test(dispatch): the charge of an open document may differ from a loaded one by a root either way\n\nOmp-Session: 01a2c09a-68b8-71e6-b718-24508eef5626\nLegion-Role: implementer\n'
c=g('commit-tree',g('write-tree','--missing-ok').strip(),'-p',H,'-F','-',data=msg.encode()).strip(); open(J+'last.sha','w').write(c+'\n'); print(c); print(g('diff','--stat',H,c))
