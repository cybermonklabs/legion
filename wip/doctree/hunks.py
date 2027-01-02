import subprocess,re,collections,sys
G,M,H=sys.argv[1:4]; P='packages/envoy/internal/dispatch/pmdoc/'
def g(*a): return subprocess.run(['git','-C',G,*a],capture_output=True,text=True).stdout
dest=collections.defaultdict(dict)
for l in open('decl.tsv'):
    r=l.rstrip('\n').split('\t')
    if len(r)==5: dest[r[1]][r[2]]=r[0]
def decls(src):
    out=[];L=src.split('\n');i=0;block=None
    for n,l in enumerate(L,1):
        m=re.match(r'func (?:\(\w*\s*\*?(\w+)(?:\[[^\]]*\])?\) )?(\w+)',l)
        t=re.match(r'(?:type|var|const) (\w+)',l)
        if m: out.append((n,(m[1]+'.' if m[1] else '')+m[2]))
        elif t: out.append((n,t[1]))
        elif re.match(r'(type|var|const|import) \(',l): block=l.split()[0]; out.append((n,'('+block))
        elif l==')': block=None
        elif block and block!='import' and (x:=re.match(r'\t(\w+)\b',l)): out.append((n,x[1]))
    return out
def at(ds,n):
    c=None
    for s,name in ds:
        if s<=n: c=name
        else: break
    return c
files=[f for f in g('diff','--name-only',M,H,'--',P+'*.go').split('\n') if f and not f.endswith('_test.go')]
for f in files:
    b=f[len(P):]
    if '/' in b or b not in dest or 'doctree' not in dest[b].values(): continue
    ds=decls(g('show',M+':'+f)); touched=set()
    for h in re.finditer(r'^@@ -(\d+)(?:,(\d+))? ',g('diff','-U0',M,H,'--',f),re.M):
        s=int(h[1]);c=1 if h[2] is None else int(h[2])
        for n in range(s,s+max(c,1)): touched.add(at(ds,n))
    d=sorted(x for x in touched if x and dest[b].get(x)=='doctree')
    o=sorted(x for x in touched if x and not x.startswith('(') and dest[b].get(x)!='doctree')
    print(b,'| doctree:',d or '-','| other:',len(o),'' if d else o[:5])
