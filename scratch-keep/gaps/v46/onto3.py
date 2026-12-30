"""onto.py : brings the files of my tree from their base 9139e0ac5259 onto f9a0e5f8f1a7, in the working copy alone."""
import os,subprocess,tempfile
T='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/'; A,B='50170741a155','fcd26b3522b1'
def show(c,p): return subprocess.run(['git','-C',T,'show',f'{c}:{p}'],capture_output=True,check=True).stdout
names=subprocess.run(['git','-C',T,'diff','--name-only',A,B,'--','packages/envoy'],capture_output=True,text=True,check=True).stdout.split()
for p in names:
    mine=open(T+p,'rb').read(); old=show(A,p); new=show(B,p)
    if mine==old: open(T+p,'wb').write(new); print('taken ',p); continue
    d=tempfile.mkdtemp(); f=[d+'/'+n for n in 'mon']
    for n,x in zip(f,(mine,old,new)): open(n,'wb').write(x)
    r=subprocess.run(['git','merge-file','-p',*f],capture_output=True); assert r.returncode==0,(p,r.returncode)
    open(T+p,'wb').write(r.stdout); print('merged',p)
