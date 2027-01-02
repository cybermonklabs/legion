import re,sys
R=sys.argv[1]+'/'; P='packages/envoy/internal/dispatch/'
pat=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def one(f,fn):
    s=open(R+f).read(); assert len(pat.findall(s))==1,f
    s=pat.sub(lambda m:fn(m.group(1),m.group(2)),s); assert '<<<<<<<' not in s; open(R+f,'w').write(s)
def names(a,b):
    all_=sorted(set(re.findall(r'"([^"]+)"',a))|set(re.findall(r'"([^"]+)"',b)))
    mine=set(re.findall(r'"([^"]+)"',a)); assert set(all_)-mine=={'ci-head-records','link-read-parking','staging-half-retirement'} and len(mine)==29,(len(mine),set(all_)-mine)
    lines,cur=[],'\t'
    for n in all_:
        w='"'+n+'",'
        if len(cur)+len(w)+1>112: lines.append(cur.rstrip()); cur='\t'
        cur+=w+' '
    return '\n'.join(lines+[cur.rstrip()])+'\n'
one(P+'store/background.go',names)
one('packages/envoy/ARCHITECTURE.md',lambda a,b:b+a)
f='packages/envoy/ARCHITECTURE.md'; s=open(R+f).read()
a="so that each process gives that try twice the time, and edits neither bring it forward nor hold it off.\n"
assert s.count(a)==1
s=s.replace(a,a+"  Each stop counts with those of the server's other steps (`Pool.NoteStopped`), so the third in a row raises their alert.\n")
open(R+f,'w').write(s)
