import json,sys,re
from collections import Counter
base,head=sys.argv[1:3]; c=Counter(); show=[]
dec=lambda s: re.sub(r"&#x([0-9A-Fa-f]+);",lambda m:"&#%d;"%int(m[1],16),s)
B=[json.loads(l) for l in open(base)]; H=[json.loads(l) for l in open(head)]
for x,y in zip(B,H):
    if x.get("error") or y.get("error"): c["error"]+=1; continue
    assert x["items"]==y["items"]
    for e,want in(("p","live"),("h","want")):
        rb,rh=x[e+"r"]==x[want],y[e+"r"]==y[want]
        c[f"{e} {'right' if rb else 'misread'} -> {'right' if rh else 'misread'}"]+=1
        if rb and x[e]!=y[e]:
            k="hex to decimal only" if dec(x[e])==dec(y[e]) else "RIGHT CHANGED"
            c[e+" "+k]+=1
            if k=="RIGHT CHANGED": show.append((e,x[e],y[e]))
        if x[e+"w"]==x["words"]!=y[e+"w"]: c[e+" WORDS LOST"]+=1; show.append((e+" lost",x[e],y[e]))
print(len(H),json.dumps(c,indent=0))
for r in show[:12]: print(json.dumps(r))
