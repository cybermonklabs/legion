import re,sys
log=open(sys.argv[1],errors='replace').read().split('\n')
seen={}
for l in log:
    m=re.search(r'--- FAIL: (Test\S+)',l)
    if m and '/' not in m.group(1): seen[m.group(1)]=1
import subprocess,os
names=sorted(seen)
d='/legion/scratch/tmp/links-drop/work/packages/envoy/internal/dispatch/'
out={}
for pkg in sorted(os.listdir(d)):
    if not os.path.isdir(d+pkg): continue
    try: r=subprocess.run(['grep','-rhoE','^func (Test[A-Za-z0-9_]+)',d+pkg,'--include=*_test.go'],capture_output=True,text=True).stdout
    except Exception: continue
    have={x.split()[1] for x in r.split('\n') if x}
    hit=[n for n in names if n in have]
    if hit: out[pkg]=hit
print(len(names),'top-level failures')
for k,v in out.items(): print(k,len(v))
open(sys.argv[2],'w').write('\n'.join(k+' '+n for k,v in out.items() for n in v)+'\n')
