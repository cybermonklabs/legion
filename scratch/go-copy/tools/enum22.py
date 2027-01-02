import json, itertools, sys
lines=["[x]: u","[y]: v 't'","  [x]: u","-","2. b","1. b","- b","*","1.","","p","# h","> q","| a |","| - |","[x] r","--","  -","```","    -",'"t"',"-\t","+ "]
n=0
with open(sys.argv[1],"w") as f:
    for k in (2,3):
        for c in itertools.product(lines,repeat=k):
            if not any(l.strip().startswith("[") and "]:" in l for l in c): continue
            t="\n".join(c)
            for w in ("","> ","i"):
                u=t if w=="" else "\n".join("> "+l for l in c) if w=="> " else "- "+"\n".join(("  "+l if i and l else l) for i,l in enumerate(c))
                f.write(json.dumps({"id":f"e22-{n}","md":u})+"\n"); n+=1
print(n)
