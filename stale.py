import subprocess,re,os,sys
G=["git","--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git"]
base,main,head=sys.argv[1:4]
def diff(a,b): return subprocess.run(G+["diff","-U0",a,b,"--",":!*.png",":!*CHANGELOG*"],capture_output=True,text=True,errors="replace").stdout
def lines(d):
    f=None
    for l in d.split("\n"):
        if l.startswith("+++ "): f=l[6:]
        elif l.startswith("--- "): pass
        elif l[:1] in "+-" and l: yield f,l[0],l[1:]
mine=list(lines(diff(main,head)))
minus="\n".join(t for _,s,t in mine if s=="-"); plus="\n".join(t for _,s,t in mine if s=="+")
words=lambda t:re.findall(r"[A-Za-z][A-Za-z'_-]*",t)
def grams(t,n): w=words(t); return {" ".join(w[i:i+n]) for i in range(len(w)-n+1)}
gone=set()
for t in minus.split("\n"): gone|=grams(t,4)
kept=set()
for t in plus.split("\n"): kept|=grams(t,4)
gone-=kept
cache={}
def at(f):
    if f not in cache: cache[f]=subprocess.run(G+["show",f"{head}:{f}"],capture_output=True,text=True,errors="replace").stdout
    return cache[f]
n=0
for f,s,t in lines(diff(base,main)):
    if s!="+" or f is None: continue
    h=grams(t,4)&gone
    if h and t in at(f): n+=1; print(f"{f}: {sorted(h)[:2]} | {t.strip()[:200]}")
print(n,file=sys.stderr)
