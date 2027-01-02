# nests6.py <out> <count> <seed> : runs of two to five blocks, unwritten paragraphs among them, in each container, with a definition
import json,random,sys
out,count,seed=sys.argv[1],int(sys.argv[2]),int(sys.argv[3])
R=random.Random(seed)
def ind(s,a,b): return "\n".join((a if i==0 else b)+l if l or i==0 else b.rstrip() for i,l in enumerate(s.split("\n")))
LEAF=["[](/a)","[\\\n](/a)","l","# h","---","```\nc\n```","[x]: /u","a [x]","|t|\n|-|\n|[x]|","[](/a)","[\\\n](/a)","l\\\nm\n==="]
def blocks(depth):
    parts=[]
    for _ in range(R.choice((1,2,2,3,3,4,5))):
        if depth<3 and R.random()<.55:
            kind=R.choice(("- ","- ","* ","1. ","- [ ] ","> ","[^1]: ","callout"))
            inner=blocks(depth+1)
            if kind=="callout": parts.append(':::callout{#c%d kind="note" title="N"}\n%s\n:::'%(R.randrange(10**6),inner))
            elif kind=="> ": parts.append(ind(inner,"> ","> "))
            elif kind=="[^1]: ": parts.append(ind(inner,"[^%d]: "%R.randrange(10**6),"    "))
            else:
                w=" "*(3 if kind=="1. " else 2)
                parts.append(ind(inner,kind,w)+("\n"+ind(blocks(depth+1),kind.replace("1","2"),w) if R.random()<.3 else ""))
        else: parts.append(R.choice(LEAF))
    sep=R.choice(("\n","\n\n","\n\n",None))
    text=parts[0]
    for p in parts[1:]: text+=(sep or R.choice(("\n","\n\n")))+p
    return text
seen=set()
with open(out,"w") as f:
    while len(seen)<count:
        md=blocks(0)
        if len(md)>160: continue
        if "[x]: /u" not in md: md+="\n\n[x]: /u"
        if md in seen: continue
        seen.add(md); f.write(json.dumps({"id":str(len(seen)),"md":md})+"\n")
