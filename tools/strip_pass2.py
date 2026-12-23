import pathlib, re, sys
out = pathlib.Path(sys.argv[1])
DIRECTIVE = re.compile(r'^\s*(//go:|//nolint|//envoyboundary:|//lint:|# keep|# gazelle:|#!|# shellcheck)')
def full_comment(l):
    s = l.strip()
    return (s.startswith("//") or s.startswith("#") or s.startswith("/*") or s.startswith("*")) and not DIRECTIVE.match(l)
def drop_trailing(l):
    # remove a trailing // comment outside quotes
    q = None
    for k, ch in enumerate(l):
        if q:
            if ch == q and l[k-1] != "\\": q = None
        elif ch in "\"'`": q = ch
        elif l.startswith("//", k) and k > 0 and l[k-1] in " \t":
            return l[:k].rstrip()
    return l
def strip(ls):
    r=[]
    for l in ls:
        if full_comment(l): continue
        r.append(drop_trailing(l))
    o=[]
    for l in r:
        if l.strip()=="" and o and o[-1].strip()=="": continue
        o.append(l)
    return o
def canon(ls): return [" ".join(l.split()) for l in ls if l.strip()!=""]
for m in sorted(out.glob("*.merged")):
    lines = m.read_text().split("\n")
    if not any(l.startswith("<<<<<<< ours") for l in lines): continue
    res=[]; i=0; left=0; fixed=0
    while i < len(lines):
        if lines[i].startswith("<<<<<<< ours"):
            j=i+1; O=[]
            while not lines[j].startswith("||||||| base"): O.append(lines[j]); j+=1
            j+=1; B=[]
            while not lines[j].startswith("======="): B.append(lines[j]); j+=1
            j+=1; T=[]
            while not lines[j].startswith(">>>>>>> main"): T.append(lines[j]); j+=1
            if canon(T) == canon(strip(B)):
                res.extend(strip(O)); fixed+=1
            else:
                res.extend(lines[i:j+1]); left+=1
            i=j+1
        else:
            res.append(lines[i]); i+=1
    m.write_text("\n".join(res))
    print(m.name.replace(".merged","").replace("packages_envoy_",""), f"stripped={fixed}", f"left={left}")
