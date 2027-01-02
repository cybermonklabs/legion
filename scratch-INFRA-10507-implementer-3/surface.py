import subprocess,os,sys
R='/legion/workspaces/cybermonklabs/legion/infra-10507'; D='/legion/scratch/tmp/ds/'
head=sys.argv[1]; main=sys.argv[2]
env=dict(os.environ,GIT_INDEX_FILE=D+'index-s')
M='packages/daemon/internal/store/migrations/20270102031700_decisions_step_gone.up.sql'
def g(*a,ok=True): 
    r=subprocess.run(['git','-C',R,*a],env=env,stdout=subprocess.PIPE,stderr=subprocess.PIPE)
    if ok and r.returncode: raise SystemExit((a,r.stderr.decode(),r.stdout.decode()[:2000]))
    return r.stdout.decode().strip()
ident=['-c','user.name=legion-implementer','-c','user.email=legion@localhost']
t=g('merge-tree','--write-tree',main,head,ok=False).split()[0]
c1=g(*ident,'commit-tree',t,'-p',main,'-p',head,'-m','scratch: main with the change')
g('read-tree',t); g('update-index','--force-remove',M); pt=g('write-tree')
p=g(*ident,'commit-tree',pt,'-p',main,'-m','scratch: a later release without the filters')
c2=g(*ident,'commit-tree',t,'-p',p,'-m','scratch: the migration after it')
print(c1,p,c2); open(D+'surface.commits','w').write(f'{c1} {p} {c2}\n')
