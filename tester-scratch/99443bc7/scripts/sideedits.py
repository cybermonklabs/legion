"""sideedits.py <clone> <base> <main> <ours before the merge>: the test functions each side added or changed in the files and packages where the two sides meet."""
import io,re,subprocess,sys,tarfile,json
c,B,M,O=sys.argv[1:]; D=['infra/core','infra/aws','infra/gcp','natsgrant','cmd/dispatch','internal/dispatch/api']
def load(r):
    z=subprocess.run(['git','-C',c,'archive',r,*[f'packages/envoy/{d}' for d in D]],capture_output=True,check=True).stdout; o={}
    with tarfile.open(fileobj=io.BytesIO(z)) as t:
        for m in t.getmembers():
            if m.isfile() and m.name.endswith('_test.go'):
                s=t.extractfile(m).read().decode(errors='replace'); tag=re.search(r'^//go:build (.*)$',s,re.M)
                for f in re.finditer(r'^func (Test\w+)\(t \*testing\.T\) \{\n.*?^\}',s,re.M|re.S): o[(m.name[len('packages/envoy/'):].rsplit('/',1)[0],f[1])]=(f[0],m.name.rsplit('/',1)[1],tag[1] if tag else '')
    return o
b,m,o=load(B),load(M),load(O)
for d in D:
    mm=[(k[1],v[1],v[2]) for k,v in m.items() if k[0]==d and (k not in b or b[k][0]!=v[0])]; oo={k[1] for k,v in o.items() if k[0]==d and (k not in b or b[k][0]!=v[0])}
    print(f'== {d}: main {len(mm)}, ours {len(oo)}, both {[x[0] for x in mm if x[0] in oo]}')
    if d!='internal/dispatch/api':
        for x in mm: print('   ',*x)
