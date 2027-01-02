# gonefrommain.py <old main> <new main> <merge>: names that main stopped declaring, used in files where the merge differs from main
import subprocess,re,sys
G='/legion/repos/github.com/cybermonklabs/legion'; M,N,C=sys.argv[1:4]
g=lambda *a: subprocess.run(['git','-C',G,*a],capture_output=True,text=True,errors='replace').stdout
rx=re.compile(r'^([+-])(?:func (?:\([^)]*\) )?|type |const |var |\t)([A-Za-z_]\w+)\b(?=[\[(]| struct| interface| = |\s+=| [a-z\[*])',re.M)
d=g('diff','-U0',M,N,'--','packages/envoy/*.go','packages/envoy/**/*.go')
minus,plus=set(),set()
for s,n in rx.findall(d): (minus if s=='-' else plus).add(n)
gone={n for n in minus-plus if len(n)>5}; print(len(gone),'names')
files=[p for p in g('diff','--name-only','--diff-filter=AM',N,C,'--','packages/envoy').split() if p.endswith('.go')]
for p in files:
    t=g('show',f'{C}:{p}'); u=set(re.findall(r'\b[A-Za-z_]\w+\b',t))&gone
    if u:
        add=g('diff','-U0',N,C,'--',p); mine=sorted(n for n in u if re.search(r'^\+.*\b'+n+r'\b',add,re.M))
        if mine: print(p,mine[:12])
