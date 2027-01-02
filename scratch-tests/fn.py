import sys,re
s=sys.stdin.read(); name=sys.argv[1]
m=re.search(r'create (or replace )?function public\.'+name+r'\(',s); a=m.start()
t=re.search(r'as (\$[a-z_]*\$)',s[a:]); tag=t.group(1); b=s.index(tag,a+t.end()); e=s.index(';',b)+1
f=s[a:e]; print(f if f.startswith('create or replace') else f.replace('create function','create or replace function',1))
