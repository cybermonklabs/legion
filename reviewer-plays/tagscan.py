import subprocess,re,sys
C='/legion/scratch/tmp/reviewer'
def g(*a): return subprocess.run([C+'/jg.sh',*a],capture_output=True,text=True).stdout
ref=sys.argv[1]; base=sys.argv[2]; d='packages/envoy/cmd/listener/'
names=[n for n in g('ls-tree','--name-only',ref,d).split('\n') if n.endswith('.go')]
p=subprocess.Popen([C+'/jg.sh','cat-file','--batch'],stdin=subprocess.PIPE,stdout=subprocess.PIPE)
import threading
threading.Thread(target=lambda:(p.stdin.write(''.join(f'{ref}:{n}\n' for n in names).encode()),p.stdin.close())).start()
src={}
for n in names:
    h=p.stdout.readline().decode().split(); src[n]=p.stdout.read(int(h[2])).decode(); p.stdout.read(1)
tag={n:(m.group(1).strip() if (m:=re.match(r'(?:(?!package ).*\n)*?//go:build (.*)\n',s[:400])) else '') for n,s in src.items()}
def decls(s):
    out=set(re.findall(r'^func (\w+)[\[(]',s,re.M))|set(re.findall(r'^type (\w+)',s,re.M))|set(re.findall(r'^(?:const|var) (\w+)',s,re.M))
    for b in re.findall(r'^(?:const|var|type) \(\n(.*?)^\)',s,re.M|re.S): out|=set(re.findall(r'^\t(\w+(?:, \w+)*)',b,re.M))
    meth=set(re.findall(r'^func \([^)]*\) (\w+)\(',s,re.M)); return {x for y in out for x in y.split(', ')},meth
T=set();U=set();TM=set();UM=set()
for n,s in src.items():
    a,m=decls(s)
    if 'testhooks' in tag[n] and '!testhooks' not in tag[n]: T|=a;TM|=m
    else: U|=a;UM|=m
ch=[n for n in g('diff','--name-only',base,ref,'--',d).split('\n') if n.endswith('.go') and n in src and 'testhooks' not in tag[n]]
print(ref,len(names),'files,',sum('testhooks' in t for t in tag.values()),'tagged; changed untagged',len(ch))
for n in ch:
    for i,l in enumerate(src[n].split('\n'),1):
        c=re.sub(r'"[^"]*"|`[^`]*`|//.*','',l)
        for w in set(re.findall(r'(?<![.\w])(\w+)\b(?!:[^=])',c))&(T-U): print('NAME',n[len(d):],i,w)
        for w in set(re.findall(r'\.(\w+)\(',c))&(TM-UM): print('method?',n[len(d):],i,w)
