import subprocess,hashlib,os,sys
G='/legion/repos/github.com/cybermonklabs/legion/.git'; D='packages/envoy/internal/dispatch/'
base=open('room.next').read().strip()
out=[]
for local,repo in (('rw','docs'),('rt','docs/roomtext'),('rp','pmdoc'),('rf','refs'),('rd','doctext')):
    if not os.path.isdir(local): continue
    held={}
    for l in subprocess.run(['git','--git-dir='+G,'ls-tree',base,D+repo+'/'],capture_output=True,text=True).stdout.splitlines():
        m,p=l.split('\t'); held[p.rsplit('/',1)[1]]=m.split()[2]
    for f in sorted(os.listdir(local)):
        if not (f.endswith('.go') or f=='BUILD.bazel') : continue
        b=open(local+'/'+f,'rb').read(); h=hashlib.sha1(b'blob %d\0'%len(b)+b).hexdigest()
        if held.get(f)!=h: out.append((D+repo+'/'+f,local+'/'+f,f in held))
for r,l,known in out: print(f'{r}={l}', '' if known else 'NEW')
