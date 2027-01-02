import subprocess,sys,re,os
base,head=sys.argv[1:3]
def sh(*a): return subprocess.run(a,capture_output=True,text=True).stdout
sel={}
for l in sh('git','show',head+':scripts/proof-selection.tsv').splitlines():
    p=l.split('\t')
    if len(p)>=3: sel[p[0]]=(p[1],p[2])
mine=set(open(os.environ['TMPDIR']+'/labels.txt').read().split())
new=set()
for f in sh('git','diff','--name-only',base,head,'--','packages/daemon').split():
    if not f.endswith('_test.go'): continue
    s=sh('git','show',f'{head}:{f}')
    if not re.search(r'^//go:build.*\be2e\b',s,re.M): continue
    for t in re.findall(r'^func (Test[A-Za-z0-9_]+)\(',s,re.M):
        k=sel.get(t,('?','not listed'))
        flag='' if k[0]!='bazel' else ('have' if k[1] in mine else 'ADD')
        if flag=='ADD': new.add(k[1])
        print(f.split('/')[-1][:-8].ljust(46),t[:70].ljust(70),k[0],flag,k[1][:150])
print('\n'.join(sorted(new)))
