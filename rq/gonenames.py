import re, subprocess, sys
G="/legion/repos/github.com/cybermonklabs/legion"; M,H=sys.argv[1:3]
def git(*a): return subprocess.run(["git","-C",G,*a],capture_output=True,text=True).stdout
d=git("diff","-U0",M,H,"--","*.go")
decl=re.compile(r'^([-+])(?:func (?:\([^)]*\) )?|type |var |const |\t)([A-Za-z_]\w*)(?=\(|\[| |,|$)')
gone,new=set(),set()
for l in d.split("\n"):
    m=re.match(r'^([-+])func (?:\([^)]*\) )?([A-Za-z_]\w*)[\(\[]',l) or re.match(r'^([-+])(?:type|var|const) ([A-Za-z_]\w*)',l) or re.match(r'^([-+])\t([A-Za-z_]\w*)\s+(?:=|[\w.\[\]*]+(?:\s|$|,))',l)
    if m: (gone if m[1]=='-' else new).add(m[2])
names=sorted(n for n in gone-new if len(n)>5)
print(len(names),"names gone from a declaration")
out=git("grep","-nwE","|".join(names),H,"--","packages/envoy/*.go","packages/envoy/**/*.go")
hits={}
for l in out.split("\n"):
    if not l: continue
    f,n,t=l.split(":",3)[1:]
    if t.strip().startswith("//"): continue
    for w in names:
        if re.search(r'\b'+w+r'\b',t): hits.setdefault(w,[]).append((f.replace("packages/envoy/",""),n,t.strip()[:110]))
for w,h in sorted(hits.items(),key=lambda x:len(x[1])):
    print("==",w,len(h)); [print("   ",*x) for x in h[:3]]
