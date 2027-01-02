# orphans.py <main> <merge>: top-level Go names that main declares and the merge no longer does, and who in the merge still uses them in the same directory
import subprocess,sys,re,collections,tarfile,io
G="/legion/repos/github.com/cybermonklabs/legion"; new,merge=sys.argv[1:3]
git=lambda *a: subprocess.run(["git","-C",G,*a],capture_output=True,check=True).stdout
changed=[l.split("\t")[1] for l in git("diff","--name-status","--no-renames",new,merge,"--","packages/*.go").decode().splitlines()]
dirs=sorted({p.rsplit("/",1)[0] for p in changed}); print(len(changed),"files in",len(dirs),"directories")
def tree(c):
    t={}
    with tarfile.open(fileobj=io.BytesIO(git("archive","--format=tar",c,"--",*dirs))) as a:
        for m in a:
            if m.isfile() and m.name.endswith(".go"): t[m.name]=a.extractfile(m).read().decode("utf-8","replace")
    return t
o,m=tree(new),tree(merge)
decl=re.compile(r"^(?:func (?:\([^)]*\) )?(\w+)|(?:type|const|var) (\w+))|^\t(\w+)(?: [\w.\[\]*]+)? += ",re.M)
names=lambda t: {n for x in decl.finditer(t) for n in x.groups() if n}
by=lambda t: {d:{p:s for p,s in t.items() if p.rsplit("/",1)[0]==d} for d in dirs}
O,M=by(o),by(m); hits=0
for d in dirs:
    gone=set().union(*[names(s) for p,s in O[d].items() if M[d].get(p)!=s],set())-set().union(*[names(s) for s in M[d].values()],set())
    gone={n for n in gone if len(n)>3}
    if not gone: continue
    rx=re.compile(r"(?<![\w.\"])("+"|".join(map(re.escape,sorted(gone,key=len,reverse=True)))+r")\b")
    for p,s in M[d].items():
        used=sorted(set(rx.findall(re.sub(r'//[^\n]*|"(?:[^"\\\n]|\\.)*"|`[^`]*`',"",s))))
        if used: hits+=1; print(p.replace("packages/envoy/",""),used[:10])
print("(end)",hits)
