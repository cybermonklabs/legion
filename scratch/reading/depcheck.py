import sys,re,subprocess
G='/legion/repos/github.com/cybermonklabs/legion/.git'
c,base=sys.argv[1:3]
sys.path.insert(0,'/legion/scratch/tmp/r8402')
from depcheck_cat import Cat
cat=Cat()
def git(*a):
    if a[0]=='show': return cat.get(a[1])
    return subprocess.run(['git','-C',G,*a],capture_output=True,text=True).stdout
dirs=set()
for f in git('diff','--name-only',base,c).split():
    if f.endswith('.go') or f.endswith('BUILD.bazel'): dirs.add(f.rsplit('/',1)[0])
M='github.com/sjawhar/envoy/'; bad=0
for d in sorted(dirs):
    b=git('show',f'{c}:{d}/BUILD.bazel')
    if not b: print('no BUILD',d); continue
    for r in re.findall(r'^(go_\w+)\((.*?)^\)',b,re.S|re.M):
        kind,body=r
        if kind not in('go_library','go_test','go_binary'): continue
        name=re.search(r'name = "([^"]+)"',body).group(1)
        def lst(k):
            m=re.search(r'^    '+k+r' = \[(.*?)\]',body,re.S|re.M); return re.findall(r'"([^"]+)"',m.group(1)) if m else []
        srcs=[s for s in lst('srcs')+([] ) if s.endswith('.go')]
        deps=set()
        for x in lst('deps'):
            x=x if not x.startswith(':') else f'//{d}{x}'
            deps.add(x.split(':')[0])
        emb=set(f'//{d}' if x.startswith(':') else x.split(':')[0] for x in lst('embed'))
        need=set(); 
        for s in srcs:
            t=git('show',f'{c}:{d}/{s}')
            if not t: print(name,d,'missing source',s); bad+=1; continue
            m=re.search(r'^import \((.*?)^\)',t,re.S|re.M); txt=m.group(1) if m else '\n'.join(re.findall(r'^import .*$',t,re.M))
            for i in re.findall(r'"([^"]+)"',txt):
                if i.startswith(M): need.add(('//packages/envoy/'+i[len(M):],s))
        for n,s in sorted(need):
            if n not in deps and n not in emb: print(f'{d}:{name} {s} needs {n}'); bad+=1
        unused=[x for x in deps if x.startswith('//packages/envoy/internal') and x not in {n for n,_ in need} and x not in emb]
        if unused and kind!='go_binary': print(f'{d}:{name} unused {unused}')
print('dependency faults',bad)
