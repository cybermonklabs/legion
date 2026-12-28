"""alltests.py <clone> <base> <head>: over every Go test file that differs, the test functions of base that head lacks or holds with another body."""
import re,subprocess,sys,collections,json
c,B,H=sys.argv[1:]; g=lambda *a: subprocess.run(['git','-C',c,*a],capture_output=True,text=True).stdout
fs=[f for f in g('diff','--no-renames','--name-only',B,H).split('\n') if f.endswith('_test.go')]
def fn(r):
    o={}
    for f in fs:
        s=g('show',f'{r}:{f}'); tag=re.search(r'^//go:build (.*)$',s,re.M)
        for m in re.finditer(r'^func ((?:Test|Fuzz|Benchmark|Example)\w*)\([^\n]*\{(?:\n.*?^\}|[^\n]*\}$)',s,re.M|re.S): o[(f.rsplit('/',1)[0],m[1])]=(m[0],f,tag[1] if tag else '')
    return o
b,h=fn(B),fn(H); d=collections.defaultdict(list)
for k,v in b.items():
    if k in h and h[k][0]!=v[0]: d[k[0]].append((k[1],h[k][2]))
gone=[k for k in b if k not in h]; new=[k for k in h if k not in b]
print('files',len(fs),'gone',gone,'new',len(new)); 
for k,v in sorted(d.items()): print(k.replace('packages/envoy/',''),len(v),sorted(v))
json.dump({k:v for k,v in d.items()},open('diffs/main-tests-edited-all.json','w'),indent=1)
