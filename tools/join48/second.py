"""second.py <message file>: what second-tree holds beside the commit in join48/second.sha, with the pin of the library, as its child; writes join48/second-work.sha."""
import os,subprocess,sys
S='/legion/scratch/tmp/edit-size.EMSQLO/'; C=S+'push-clone.git'; F=S+'second-tree/'; idx=S+'join48/index.second'
N,E='legion-implementer[bot]','343353655+legion-implementer[bot]@users.noreply.github.com'
env=dict(os.environ,GIT_INDEX_FILE=idx,GIT_AUTHOR_NAME=N,GIT_AUTHOR_EMAIL=E,GIT_COMMITTER_NAME=N,GIT_COMMITTER_EMAIL=E); env.pop('GIT_NO_LAZY_FETCH',None)
def g(*a,data=None): return subprocess.run(['git','-C',C,*a],env=env,input=data,stdout=subprocess.PIPE,check=True).stdout.decode()
base=open(S+'join48/second.sha').read().strip(); D='packages/envoy/internal/dispatch/docs/'
have={}
for line in g('ls-tree','-r',base).splitlines():
    meta,path=line.split('\t'); have[path]=meta.split()
paths=[os.path.relpath(os.path.join(r,f),F) for r,_,fs in os.walk(F) for f in fs if f!='.made']
# BUILD.bazel: each new file of the package goes into its list, in order
b=open(F+D+'BUILD.bazel').read()
for p in sorted(paths):
    n=p[len(D):]
    if p.startswith(D) and '/' not in n and n.endswith('.go') and p not in have and f'"{n}"' not in b:
        test=n.endswith('_test.go'); lines=b.split('\n'); names=[i for i,l in enumerate(lines) if l.startswith('        "') and l.endswith('.go",') and ('_test.go' in l)==test]
        # the longest run of one list
        runs=[]; 
        for i in names:
            if runs and runs[-1][-1]==i-1: runs[-1].append(i)
            else: runs.append([i])
        run=max(runs,key=len); at=next((i for i in run if lines[i].strip().strip('",')>n),run[-1]+1)
        lines.insert(at,f'        "{n}",'); b='\n'.join(lines)
open(F+D+'BUILD.bazel','w').write(b)
hashes=g('hash-object','-w','--stdin-paths',data='\n'.join(F+p for p in paths).encode()).split()
changed=[(p,h) for p,h in zip(paths,hashes) if p not in have or have[p][2]!=h]
if os.path.exists(idx): os.remove(idx)
g('read-tree',base)
for p,h in changed: g('update-index','--add','--cacheinfo',f"{have[p][0] if p in have else '100644'},{h},{p}")
for p in ('packages/daemon/go.mod','packages/daemon/go.sum','packages/envoy/infra/go.mod','packages/envoy/infra/go.sum','tools/go.mod'):
    g('update-index','--cacheinfo','100644,'+g('rev-parse','refs/scratch/pin45:'+p).strip()+','+p)
c=g('commit-tree',g('write-tree','--missing-ok').strip(),'-p',base,'-F','-',data=open(S+sys.argv[1]).read().encode()).strip()
open(S+'join48/second-work.sha','w').write(c+'\n'); print(c); print(g('diff','--no-renames','--stat',base,c))
