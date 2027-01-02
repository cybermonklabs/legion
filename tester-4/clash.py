# usage: clash.py <commit>   names that the kit and the tree both declare at package level in mergewindow_test
import re,subprocess,sys,glob
g=['git','--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git']; d='packages/envoy/internal/dispatch/mergewindow'
c=sys.argv[1]
files=[l for l in subprocess.run(g+['ls-tree','--name-only',c,d+'/'],capture_output=True,text=True,check=True).stdout.split() if l.endswith('_test.go')]
r=subprocess.run(g+['cat-file','--batch'],input=('\n'.join(f'{c}:{f}' for f in files)).encode()+b'\n',capture_output=True,check=True).stdout
def names(t):
    out=set(re.findall(r'^(?:func|type|var|const) (\w+)',t,re.M))
    for b in re.findall(r'^(?:var|const|type) \(\n(.*?)^\)',t,re.M|re.S): out|=set(re.findall(r'^\t(\w+)(?:,\s*\w+)*\s',b,re.M))
    return out
def methods(t): return set(re.findall(r'^func \(\w+ \*?(\w+)\) (\w+)',t,re.M))
tree={}; i=0
for f in files:
    e=r.index(b'\n',i); n=int(r[i:e].split()[2]); t=r[e+1:e+1+n].decode(); i=e+2+n
    if re.search(r'^package mergewindow_test',t,re.M):
        for x in names(t): tree[x]=f.split('/')[-1]
kit={}
for f in sorted(glob.glob('/legion/scratch/tmp/t4/kit/*_test.go')):
    t=open(f).read()
    for x in names(t):
        if x in kit and x not in('init','_'): print('TWICE in kit',x,f,kit[x])
        kit[x]=f.split('/')[-1]
print(len(tree),'names in the tree',len(kit),'in the kit'); print('CLASH',[(x,kit[x],tree[x]) for x in kit if x in tree])
