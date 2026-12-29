"""nonsmall.py <full head> <full main in it> <file to write>: the medium and large test labels of each Go package that both the head's own side and main changed since their merge base, which ci's lists never name. Reads the BUILD files; a shard n of x is x_shard_n (n>1)."""
import re,subprocess,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); H,M,F=sys.argv[1:4]; g=lambda *a:subprocess.run(['git','-C',W+'/trial',*a],capture_output=True,text=True).stdout
ours={l.rsplit('/',1)[0] for l in g('diff','--name-only',M,H,'--','*.go').split() if '/' in l}; old=sys.argv[4]; b=g('merge-base',old,M).strip(); theirs={l.rsplit('/',1)[0] for l in g('diff','--name-only',b,M,'--','*.go').split() if '/' in l}
out=[]
for d in sorted(ours&theirs):
    s=g('show',f'{H}:{d}/BUILD.bazel')
    for m in re.finditer(r'^(go_test|go_test_part|go_tagged_test)\((.*?)^\)',s,re.M|re.S):
        n=re.search(r'^    name = "([^"]+)"',m[2],re.M); z=re.search(r'^    size = "(\w+)"',m[2],re.M); k=re.search(r'^    shards = (\d+)',m[2],re.M)
        if n and (z[1] if z else 'medium')!='small': out+=[f'//{d}:{n[1]}']+[f'//{d}:{n[1]}_shard_{i}' for i in range(2,int(k[1])+1 if k else 2)]
open(F,'w').write('\n'.join(out)+'\n'); import collections; print(len(out),dict(collections.Counter(x.split(':')[0] for x in out)))
