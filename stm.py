import re,sys,glob,os
for p in sorted(glob.glob(sys.argv[1]+"/*.sql")):
    s=re.sub(r"--[^\n]*","",open(p).read())
    hits=[]
    for st in s.split(";"):
        t=" ".join(st.split())
        if re.search(r"\b(projects|design_gates|artifacts|gated_steps)\b|'decisions'",t): 
            for m in re.finditer(r".{0,70}\b(?:projects|design_gates|artifacts|gated_steps)\b.{0,50}|.{0,60}'decisions'.{0,40}",t): hits.append(m.group(0))
    print("##",os.path.basename(p)[:70],len(hits))
    for h in hits[:8]: print("    ",h)
