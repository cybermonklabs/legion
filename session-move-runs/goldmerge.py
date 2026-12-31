import subprocess,sys,os,re
D='/legion/scratch/tmp/command.25/gold/'
def show(r,f): return subprocess.run(['git','show',f'{r}:{f}'],capture_output=True,check=True).stdout.decode()
B,O,M='12dc49f3c791447421e8aec157d3a0861d0e068b','7b85a92bc2e8','766a69a20060670cb285b2a49a0ac6f35f00367d'
MARK='\u0001\n'
def split(s): return re.sub(r'(,\s|\\n)',lambda m:m.group(1).replace('\n','\u0002')+MARK if '\n' not in m.group(1) else m.group(1),s)
for f in sys.argv[1:]:
    n=f.replace('/','_')
    for k,r in (('b',B),('o',O),('m',M)): open(D+n+'.'+k,'w').write(split(show(r,f)))
    p=subprocess.run(['git','merge-file','-p',D+n+'.o',D+n+'.b',D+n+'.m'],capture_output=True)
    out=p.stdout.decode()
    c=out.count('<<<<<<< ')
    print(f.split('/')[-1],'conflicts',c)
    if c:
        for m in re.finditer(r'<<<<<<< .*?>>>>>>> [^\n]*\n',out,flags=re.S): print(repr(m.group(0))[:700])
        open(D+n+'.out','w').write(out)
        continue
    open(f,'w').write(out.replace(MARK,''))
