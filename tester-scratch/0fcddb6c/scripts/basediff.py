"""basediff.py <clone> <base> <head>: every test function that both commits hold, in the packages of c-order, whose body differs; writes the diffs."""
import difflib,re,subprocess,sys
c,B,H=sys.argv[1:]
g=lambda *a: subprocess.run(['git','-C',c,*a],capture_output=True,text=True,check=True).stdout
P=['internal/dispatch/outbox','internal/bus','cmd/dispatch','natsgrant','internal/dispatch/duty','infra/core','infra/aws','infra/gcp']
import io,tarfile
def load(r):
    z=subprocess.run(['git','-C',c,'archive',r,*[f'packages/envoy/{d}' for d in P]],capture_output=True,check=True).stdout; t=tarfile.open(fileobj=io.BytesIO(z)); out={d:{} for d in P}
    for m in t.getmembers():
        d,_,f=m.name.removeprefix('packages/envoy/').rpartition('/')
        if d in out and f.endswith('_test.go'):
            for x in re.finditer(r'^func (Test\w+)\(.*?^}\n',t.extractfile(m).read().decode(),re.M|re.S): out[d][x.group(1)]=x.group(0)
    return out
A={r:load(r) for r in (B,H)}
fn=lambda r,d: A[r][d]
o=open('diffs/base-tests-edited.diff','w')
for d in P:
    b,h=fn(B,d),fn(H,d); ch=sorted(t for t in b if t in h and b[t]!=h[t]); gone=sorted(t for t in b if t not in h)
    print(d,len(b),'edited',len(ch),ch,'gone',gone)
    for t in ch: o.write(f'### {d} {t}\n'+''.join(l+'\n' for l in difflib.unified_diff(b[t].split('\n'),h[t].split('\n'),lineterm='',n=1) if not l.startswith(('---','+++')))+'\n')
