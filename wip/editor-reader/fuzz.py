import json,random,sys
seed,n,out=int(sys.argv[1]),int(sys.argv[2]),sys.argv[3]
R=random.Random(seed)
NAMES=["r","s","x","y","R"]
URLS=["/u","https://e.x/a","www.a.test","a@b.test","<https://b.test/a b>","https://e.x/a\\_b*c*","mailto:x","dispatch://INFRA-1/https://a.test","/u&amp;v","<>","/a(b)"]
TITLES=["",""," 't'",' "see https://c.test"',"\n  'over\n      two'"," (a\n b)"," 'a\f\nb\u00a0'"]
def definition():
    n=R.choice(NAMES); t=R.choice(TITLES)
    if "\n" in t: n="w"
    if "\n" not in t and R.random()<.1: n=R.choice(["https://l.test","a\\]b","a  b","a\nb","*e*"])
    return f"[{n}]:{R.choice([' ',' ','  ',chr(10),chr(9)])}{R.choice(URLS)}{t}"
def use():
    n=R.choice(NAMES)
    return R.choice(["a [{0}]","[t][{0}]","![p][{0}]","[*e*][{0}]","[{0}][]","[![i](/i.png)][{0}]","[*![i](/i.png)*][{0}]","[<https://u.test>][{0}]","[www.a.test][{0}]","[`c`][{0}]","[ ][{0}]","[t\n u][{0}] z","**[{0}]**","[![a][s]][{0}]","[&nbsp;][{0}]","[&#32;][{0}]","[a\\\nb][{0}]","[t](/in) b"]).format(n)
def leaf():
    return R.choice(["a","b c","a\nb","# h","***","```\nc\n```","| t |\n| - |\n| u |","    i","a <b\n     c='d'>e</b> f","h\n===","q\\\nz"])
def indent(s,first,rest):
    ls=s.split("\n")
    return "\n".join((first if i==0 else (rest if l.strip() or R.random()<.0 else rest.rstrip()))+l for i,l in enumerate(ls))
def blocks(d,k=None):
    k=k or R.choice([1,2,2,3,4])
    parts=[]
    for _ in range(k):
        x=R.random()
        if x<.35: parts.append(definition())
        elif x<.55: parts.append(use())
        elif x<.7 or d==0: parts.append(leaf())
        elif x<.88:
            m=R.choice(["- ","- ","* ","1. ","2) ","- [ ] ","- [x] "]); items=[]
            pad=" "*len(m) if "[" not in m else "  "
            for _ in range(R.choice([1,1,2,3])):
                items.append(indent(blocks(d-1),m,pad))
            parts.append(R.choice(["\n","\n","\n\n"]).join(items))
        elif x<.94: parts.append(indent(blocks(d-1),"> ","> "))
        elif x<.97: parts.append(':::callout{#c%d kind="note" title="T"}\n%s\n:::'%(R.randrange(10**6),blocks(d-1)))
        else:
            parts.append(indent(blocks(d-1),f"[^{R.randrange(10**4)}]: ","    "))
    o=parts[0]
    for p in parts[1:]: o+=R.choice(["\n","\n\n","\n\n"])+p
    return o
with open(out,"w") as f:
    for i in range(n):
        t=blocks(3)
        if R.random()<.5: t+="\n\n"+" ".join(use() for _ in range(2))
        if R.random()<.1: t=t.replace("\n",R.choice(["\r","\r\n"]))
        f.write(json.dumps({"id":f"f{seed}.{i}","md":t})+"\n")
