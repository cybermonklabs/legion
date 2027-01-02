import re,sys
from collections import Counter
cur=None; c=Counter()
for l in open(sys.argv[1],errors="replace"):
    l=l.replace("\x16","")
    m=re.match(r"=== (RUN|NAME|CONT)\s+(\S+)",l)
    if m: cur=m[2]
    if "cloned from" in l: c[cur]+=1
for k,v in c.most_common(25): print(v,k)
