import re,sys
cur=None; live={}; made=0; peak=(0,0); out=[]
for n,l in enumerate(open(sys.argv[1],errors="replace"),1):
    l=l.replace("\x16","")
    m=re.match(r"=== (RUN|NAME|CONT|PAUSE)\s+(\S+)",l)
    if m:
        if m[1]!="PAUSE": cur=m[2]
        continue
    m=re.match(r"\s*--- (PASS|FAIL|SKIP): (\S+)",l)
    if m:
        live.pop(m[2],None); continue
    if "cloned from" in l:
        made+=1; live.setdefault(cur,[]).append(n)
    if "No space left" in l:
        print("line",n,"made",made,"live",sum(map(len,live.values())),"tests",len(live))
        for k,v in live.items(): print("  ",len(v),k)
    s=sum(map(len,live.values()))
    if s>peak[0]: peak=(s,n,len(live))
print("made",made,"peak live (databases, line, tests)",peak)
