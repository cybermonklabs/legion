import sys,re
t=open(sys.argv[1],errors='replace').read()
from collections import Counter
c=Counter()
for m in re.finditer(r'^ "((?:doc|fence) [ph]: [^"]+)": (\d+)',t,re.M): c[m[1]]+=int(m[2])
for k,v in sorted(c.items()): print(v,k)
s=Counter()
for m in re.finditer(r'^SERVER +(\d+)  (.*)$',t,re.M): s[m[2]]+=int(m[1])
for k,v in sorted(s.items()): print(v,k)
