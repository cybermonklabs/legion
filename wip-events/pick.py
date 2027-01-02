import sys,re
d=open(sys.argv[1],errors='replace').read(); pats=sys.argv[2:]
for part in re.split(r'(?m)^(?=diff --git )',d):
    n=part.split('\n',1)[0].split(' b/')[-1]
    if any(re.search(p,n) for p in pats): print(part)
