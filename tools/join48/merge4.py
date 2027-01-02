"""merge4.py <head> <main> <conflicted tree>: join48/head.sha = main merged into head; the file list of docs/BUILD.bazel keeps the names of both sides."""
import os,re,subprocess,sys
S='/legion/scratch/tmp/edit-size.EMSQLO/'; J=S+'join48/'; C=S+'push-clone.git'; idx=J+'index.merge4'
N,E='legion-implementer[bot]','343353655+legion-implementer[bot]@users.noreply.github.com'
env=dict(os.environ,GIT_INDEX_FILE=idx,GIT_AUTHOR_NAME=N,GIT_AUTHOR_EMAIL=E,GIT_COMMITTER_NAME=N,GIT_COMMITTER_EMAIL=E)
def g(*a,data=None): return subprocess.run(['git','-C',C,*a],env=env,input=data,stdout=subprocess.PIPE,check=True).stdout.decode()
X,M,T=sys.argv[1:4]; f='packages/envoy/internal/dispatch/docs/BUILD.bazel'
t=g('show',T+':'+f); H=re.compile(r'^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n',re.M|re.S); assert len(H.findall(t))==1
t=H.sub(lambda m:''.join(sorted((m[1]+m[2]).splitlines(True))),t)
if os.path.exists(idx): os.remove(idx)
g('read-tree',T); g('update-index','--cacheinfo',f"100644,{g('hash-object','-w','--stdin',data=t.encode()).strip()},{f}")
msg='Merge main into the size limit of a browser edit\n\nOmp-Session: 01a2c09a-68b8-71e6-b718-24508eef5626\nLegion-Role: implementer\n'
c=g('commit-tree',g('write-tree','--missing-ok').strip(),'-p',X,'-p',M,'-F','-',data=msg.encode()).strip(); open(J+'head.sha','w').write(c+'\n'); print(c)
