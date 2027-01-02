import subprocess,re,sys,posixpath
g,c=sys.argv[1:3]
run=lambda *a:subprocess.run(['git','-C',g,*a],capture_output=True,check=True).stdout.decode()
fs=[f for f in run('ls-tree','-r','--name-only',c,'--','packages/proof-editor/src','packages/proof-editor/scripts').split() if f.endswith(('.ts','.tsx'))]
p=subprocess.run(['git','-C',g,'cat-file','--batch'],input=''.join(f'{c}:{f}\n' for f in fs).encode(),capture_output=True).stdout
t={};at=0
for f in fs:
    e=p.index(b'\n',at);n=int(p[at:e].split()[2]);t[f]=p[e+1:e+1+n].decode();at=e+2+n
bad=0
for f,s in t.items():
    for m in re.finditer(r'(?:import|export)\s+(?:type\s+)?\{([^}]*)\}\s*from\s*"(\.[^"]+)"',s):
        q=posixpath.normpath(posixpath.join(posixpath.dirname(f),m[2]))
        q=next((x for x in (re.sub(r'\.js$','.ts',q),re.sub(r'\.js$','.tsx',q),q) if x in t),None)
        if not q: continue
        o=t[q]
        if re.search(r'export \* from',o): continue
        for n in m[1].split(','):
            n=re.sub(r'^type\s+','',n.strip()).split(' as ')[0].strip()
            if n and not re.search(r'export\s+(?:declare\s+|async\s+|abstract\s+)*(?:function\*?|const|let|class|type|interface|enum)\s+'+re.escape(n)+r'\b',o) and not re.search(r'export\s+(?:type\s+)?\{[^}]*\b'+re.escape(n)+r'\b[^}]*\}',o):
                bad+=1;print(f,'imports',n,'from',q)
print(len(fs),'files,',bad,'missing')
