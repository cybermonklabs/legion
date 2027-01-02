"""names.py <clone> <base> <head>: identifiers of the Go lines that head adds to base, which base holds nowhere and head does not declare"""
import re,subprocess,sys
c,b,h=sys.argv[1:]
def g(*a,inp=None): return subprocess.run(['git','-C',c,*a],capture_output=True,input=inp,check=True).stdout
ls=[l.split(b'\t') for l in g('ls-tree','-r',b,'packages/envoy').splitlines()]
ids=[m.split()[2] for m,p in ls if p.endswith(b'.go')]
known=set(re.findall(rb'[A-Za-z_]\w*',g('cat-file','--batch',inp=b'\n'.join(ids)+b'\n')))
print(len(ids),'files',len(known),'names')
added={}; f=None
for l in g('diff','-U0',b,h,'--','*.go').splitlines():
    if l.startswith(b'+++ '): f=l[6:]
    elif l.startswith(b'+') and not l.startswith(b'+++'):
        code=re.sub(rb'"(?:\\.|[^"\\])*"|//.*|`[^`]*`',b'',l[1:])
        for w in re.findall(rb'[A-Za-z_]\w*',code): added.setdefault(w,[]).append((f,l))
decl=rb'(?:func (?:\([^)]*\) )?%s\b|type %s\b|(?:var|const) .*\b%s\b|^\+\s*%s\b(?:,| :?=| [\w*\[\].]+)|\b%s\b(?:, \w+)* :?= |[(,] ?%s (?:\.\.\.)?[\w*\[\].(]|\b%s:)'
for w,at in sorted(added.items()):
    if w in known: continue
    if any(re.search(decl.replace(b'%s',re.escape(w)),l) for _,l in at): continue
    print(w.decode(),'|',at[0][0].decode().split('/dispatch/')[-1],'|',at[0][1].decode()[:150])
