import sys,re
# usage: rd.py <log> <commit prefix> <section prefix or -> [lines] [width]
log,commit,section=sys.argv[1:4]; n=int(sys.argv[4]) if len(sys.argv)>4 else 40; w=int(sys.argv[5]) if len(sys.argv)>5 else 300
on=False; here=section=="-"; out=[]
for l in open(log,"rb").read().decode(errors="replace").split("\n"):
    if l.startswith("==== start "): on=l[11:].startswith(commit); 
    if not on or l.startswith("legion-remote"): continue
    if section!="-" and l.startswith("== "): here=l[3:].startswith(section)
    if not here or not l.strip() or re.match(r"refused|removed| *stored| *new |.*(INFO|WARN|go: downl)",l): continue
    out.append(l[:w])
for l in out[:n]: print(l)
print("--",len(out),"lines")
