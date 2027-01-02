import subprocess,re,sys,collections
tree,pkg=sys.argv[1:3]
names=[n for n in subprocess.run(['git','ls-tree','--name-only',tree,pkg+'/'],capture_output=True,text=True).stdout.split() if n.endswith('.go')]
out=subprocess.run(['git','cat-file','--batch'],input='\n'.join(f'{tree}:{n}' for n in names)+'\n',capture_output=True,text=True,errors='replace').stdout
pos=0; seen=collections.defaultdict(list)
for n in names:
    head=out.index('\n',pos); size=int(out[pos:head].split()[-1]); 
    raw=out[head+1:].encode('utf-8','replace')[:size].decode('utf-8','replace'); pos=head+1+len(raw)+1
    for m in re.finditer(r'^func (\([^)]*\) )?(\w+)',raw,re.M):
        recv=re.sub(r'^\(\w* ?\*?|\) $','',m.group(1) or '')
        if m.group(2)!='init': seen[recv.strip(),m.group(2)].append(n.split('/')[-1])
for k,v in seen.items():
    if len(v)>1 and not any('nohooks' in x or 'testhooks' in x or '_enabled' in x or '_disabled' in x for x in v): print(k,v)
for w in ('LockAdvisoryShared','elsewherePause'): print(w,seen.get(('',w)))
