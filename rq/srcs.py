import subprocess,re,sys
G='/legion/repos/github.com/cybermonklabs/legion'; C,N=sys.argv[1:3]
g=lambda *a: subprocess.run(['git','-C',G,*a],capture_output=True,text=True).stdout
dirs=sorted({p.rsplit('/',1)[0] for p in g('diff','--name-only',N,C).split() if p.endswith('.go')})
for d in dirs:
    b=g('show',f'{C}:{d}/BUILD.bazel'); named=set(re.findall(r'"([A-Za-z0-9_]+\.go)"',b)); have={p.rsplit('/',1)[1] for p in g('ls-tree','--name-only',C,d+'/').split() if p.endswith('.go')}
    if named!=have: print(d,'named only',named-have,'unnamed',have-named)
print(len(dirs),'packages')
