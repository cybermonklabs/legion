import json,sys,glob
out=[]
for f in sorted(glob.glob(sys.argv[1]+"/*.trace")):
    for line in open(f,errors="replace"):
        if "Source document" not in line: continue
        o=json.loads(line)
        if o.get("type")!="frame-snapshot": 
            continue
        s=o["snapshot"]
        def walk(n,path):
            if isinstance(n,str):
                if "Source document" in n: out.append((s.get("timestamp"),s.get("snapshotName"),path[-6:]))
            elif isinstance(n,list) and n and isinstance(n[0],str):
                a=n[1] if len(n)>1 and isinstance(n[1],dict) else {}
                tag=n[0]+str({k:v for k,v in a.items() if k!="class"})[:200]
                for c in n[2:] if a or (len(n)>1 and isinstance(n[1],dict)) else n[1:]: walk(c,path+[tag])
        walk(s["html"],[])
for o in out: print(o)
