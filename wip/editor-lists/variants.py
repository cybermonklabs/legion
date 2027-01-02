"""variants.py <src dir> <mutate file> [<words of a name>...]: three files beside the others for each break"""
import sys,re,os
src,m=sys.argv[1:3]; ns={}; exec(re.search(r'^M=\[.*?^\]',open(m).read(),re.S|re.M).group(0),ns)
only=sys.argv[3:]
L=open(src+'/quoted-list-spacing.ts').read(); W=open(src+'/markdown-writer.ts').read(); H=open(src+'/lib-headless.ts').read()
for name,a,b in ns['M']:
    if only and not any(o in name for o in only): continue
    n=re.sub('[^a-z]+','-',name)
    if L.count(a)!=1: print('NO MATCH',name,L.count(a),file=sys.stderr); continue
    open(f'{src}/quoted-list-spacing--{n}.ts','w').write(L.replace(a,b))
    w=W.replace('./quoted-list-spacing.js',f'./quoted-list-spacing--{n}.js'); h=H.replace('./markdown-writer.js',f'./markdown-writer--{n}.js'); assert w!=W and h!=H
    open(f'{src}/markdown-writer--{n}.ts','w').write(w); open(f'{src}/lib-headless--{n}.ts','w').write(h)
    print(f'{src}/lib-headless--{n}.ts')
