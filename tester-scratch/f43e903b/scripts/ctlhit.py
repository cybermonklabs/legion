"""ctlhit.py <old head> <new head> <plan45.json> <mutants dir>: the planted faults whose edited functions or named tests differ between two heads."""
import io,json,os,re,subprocess,sys,tarfile
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); O,H,P,M=sys.argv[1:]; C=W+'/trial'
D=['internal/dispatch/outbox','internal/bus','cmd/dispatch','natsgrant','internal/dispatch/duty','internal/testnats']
FN=re.compile(r'^func (?:\((?:\w+ )?\*?(\w+)[^)]*\) )?(\w+)[^\n]*\{\n.*?^\}',re.M|re.S)
fn=lambda s:{(m[1] or '',m[2]):m[0] for m in FN.finditer(s)}
rest=lambda s:re.sub(r'\s+',' ',re.sub(r'//[^\n]*','',FN.sub('',s)))
def load(r):
    z=subprocess.run(['git','-C',C,'archive',r,*[f'packages/envoy/{d}' for d in D]],capture_output=True,check=True).stdout
    with tarfile.open(fileobj=io.BytesIO(z)) as t: return {m.name[len('packages/envoy/'):]:t.extractfile(m).read().decode(errors='replace') for m in t.getmembers() if m.isfile() and m.name.endswith('.go')}
o,h=load(O),load(H); hit=[]
def tests(s,pkg): return {k[1]:v for f,x in s.items() if os.path.dirname(f)==pkg and f.endswith('_test.go') for k,v in fn(x).items()}
T={}
for c in json.load(open(P))['controls']:
    d=f"{M}/{c['mutant']}"; why=[]
    for f in json.load(open(d+'/files.json'))['files']:
        m=open(f'{d}/{f}').read(); a,b,x=fn(o.get(f,'')),fn(h[f]),fn(m)
        why+=[f"{f.split('/')[-1]}:{k[1]}" for k in b if x.get(k)!=b[k] and a.get(k)!=b[k]]
        if rest(m)!=rest(h[f]) and rest(o.get(f,''))!=rest(h[f]): why.append(f.split('/')[-1]+': outside functions')
    k=c['pkg']; T.setdefault(k,(tests(o,k),tests(h,k))); t=[r for r in c['roots'] if T[k][0].get(r)!=T[k][1].get(r)]
    if why or t: hit.append(c['label']); print(c['label'],k,c['mutant'],'| edits changed code:',why,'| changed tests:',t)
print('controls',len(json.load(open(P))['controls']),'to run again:',hit)
