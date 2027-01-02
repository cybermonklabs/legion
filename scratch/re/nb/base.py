import os, re, subprocess
R=os.environ["TMPDIR"]+"/re/"
exec(open(R+"m/mk.py").read())
S=g("rev-parse","refs/r8402/infra-8402/reading-stored")
A=g("rev-parse","a678f12b9a")
t,_=merge(A,S)
conf=[l.split(" in ")[-1] for l in open(R+"base.merge").read().split("\n") if l.startswith("CONFLICT")]
files={}
for p in conf:
    s=show(t,p).decode()
    def both(m):
        a,b=m.group(1).split("\n"),m.group(2).split("\n")
        if p.endswith(".bazel"): return "\n".join(sorted(set(x for x in a+b if x)))+"\n"
        fields=lambda l: {x.split()[0]:x for x in l if x.split()}
        fa,fb=fields(a),fields(b)
        order=list(fb)
        for i,n in enumerate(fa):
            if n not in fb: order.insert(i,n)
        return "\n".join((fa.get(n) or fb[n]) for n in order)+"\n"
    s=re.sub(r"<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n",both,s,flags=re.S)
    assert "<<<<<<<" not in s
    if p.endswith(".go"):
        s=subprocess.run(["gofmt"],input=s,capture_output=True,text=True,check=True).stdout
    files[p]=s.encode()
nt=tree(t,files)
c=commit(nt,[A,S],"merge infra-8402/reading-stored into the editor's reading (INFRA-8402)")
open(R+"nb/base","w").write(c); print(c)
