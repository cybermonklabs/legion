import re,subprocess,os,sys
B='/legion/scratch/tmp/t2/'; O,H=sys.argv[1:]
def g(*a,env=None):
    r=subprocess.run(['git','-C',B+'clone',*a],capture_output=True,text=True,env={**os.environ,**(env or {})}); return r.returncode,r.stdout,r.stderr
changed=set(g('diff','--name-only',O,H)[1].split()); idx=B+'up/idx-carry2'; g('read-tree',H,env={'GIT_INDEX_FILE':idx}); seen=set(); bad=0
for n in range(1,12):
    d=f'{B}work/up24d{n}/patches/'
    for p in sorted(os.listdir(d)):
        if p in seen: continue
        seen.add(p); t=open(d+p).read(); files=set(re.findall(r'^(?:\+\+\+ b|--- a)/(\S+)',t,re.M))
        rc,_,e=g('apply','--cached','--check',d+p,env={'GIT_INDEX_FILE':idx}); hit=sorted(f for f in files if f in changed)
        if rc or hit: bad+=1; print(f'{p[:-6]:28} applies={"yes" if rc==0 else "NO "+e.strip()[:140]} touches a changed file: {hit}')
print('cases',len(seen),'named above',bad); os.remove(idx)
