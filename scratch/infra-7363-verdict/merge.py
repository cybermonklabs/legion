"""merge.py log: averages the parts of plan4/plan5 and cover2 over their offsets."""
import sys,re,collections
S=collections.defaultdict(lambda:[0,None]); order=[]; case=None
for l in open(sys.argv[1],errors="replace"):
    l=re.sub(r"^.*?(?=CASE |   |\d+ searches,)","",l.rstrip("\n")) if "CASE " in l else l.rstrip("\n")
    m=re.match(r"CASE (.*?), (\d+) clones from \d+(.*)",l) or re.match(r"(\d+ searches, .*?), (\d+) clones(: says.*)",l)
    if m: case=(m[1]+m[3],int(m[2])); continue
    if not case or not l.startswith("   ") or "%" not in l: continue
    head=re.sub(r" +"," ",re.sub(r"[\d.]+%","#%",l)); nums=list(map(float,re.findall(r"([\d.]+)%",l))); k=(case[0],head)
    if k not in S: order.append(k)
    S[k][0]+=case[1]; S[k][1]=[a+b*case[1] for a,b in zip(S[k][1] or [0]*len(nums),nums)]
last=None
for k in order:
    n,x=S[k]
    if k[0]!=last: print(f"\n{k[0]} [{n} clones]"); last=k[0]
    it=iter(x); print(re.sub(r" *#%",lambda _:f"{next(it)/n:6.1f}%",k[1]))
