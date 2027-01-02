"""mutate_all.py <packages> <mutate.py>: each break of mutate.py in a copy of the package of its own, side by side"""
import sys,re,os,shutil,tempfile,subprocess
from concurrent.futures import ThreadPoolExecutor
P,m=sys.argv[1],open(sys.argv[2]).read(); ns={}; exec(re.search(r'^M=\[.*?^\]',m,re.S|re.M).group(0),ns)
def one(x):
    name,a,b=x; d=tempfile.mkdtemp(); E=f'{d}/packages/proof-editor'; os.makedirs(f'{d}/packages')
    for k in os.listdir(P):
        if k!='proof-editor': os.symlink(f'{P}/{k}',f'{d}/packages/{k}')
    shutil.copytree(f'{P}/proof-editor',E,symlinks=True,ignore=shutil.ignore_patterns('node_modules')); os.symlink(f'{P}/proof-editor/node_modules',f'{E}/node_modules')
    L=f'{E}/src/quoted-list-spacing.ts'; s=open(L).read()
    if name and s.count(a)!=1: return f'NO MATCH {name} {s.count(a)}'
    open(L,'w').write(s.replace(a,b) if name else s)
    r=subprocess.run(['bun','test','tests/written-lists.test.ts','--timeout','120000'],cwd=E,capture_output=True,text=True); o=r.stdout+r.stderr
    f=re.findall(r'^\(fail\) (.*?) \[',o,re.M); n=re.search(r'^\s*(\d+) fail',o,re.M); ran=re.search(r'^Ran (\d+) tests',o,re.M)
    return f"{'CAUGHT' if r.returncode else 'MISSED'} {name or 'nothing broken: must be missed'} | {n and n.group(1)} of {ran and ran.group(1)} fail | {f[0][:120] if f else (o[-300:] if r.returncode else '')}"
with ThreadPoolExecutor(12) as p:
    R=list(p.map(one,[('','','')]+ns['M']))
print('\n'.join(R)); print(sum(r.startswith('CAUGHT') for r in R),'caught of',len(R)-1)
