import re,sys
p=sys.argv[1]; s=open(p).read()
t,n=re.subn(r'\}, \{\n(?:\t(?!name: )[^\n]*\n)*\tname: +"events_repo_project",\n(?:\t[^\n]*\n)*','',s); assert n==1,n
assert 'events_repo_project' in s and 'events_repo_project' not in t; open(p,'w').write(t)
p=sys.argv[2]; s=open(p).read()
t,n=re.subn(r'insert into public\.key_fills[^;]*;\n','',s); assert n==1,n
open(p,'w').write(t if re.sub(r'--[^\n]*\n|\s','',t) else t+"select 1;\n")
