import os,re,sys
rx=re.compile(sys.argv[1]); skip=re.compile(sys.argv[2]) if len(sys.argv)>2 and sys.argv[2] else None
root="api"
for d,ds,fs in os.walk(root):
    ds[:]=[x for x in ds if x not in("tests","testdata","apicode","apitest")]
    for x in sorted(fs):
        if not x.endswith(".go") or x.endswith("_test.go"): continue
        for k,l in enumerate(open(os.path.join(d,x),encoding="utf8"),1):
            s=l.strip()
            if s.startswith("//") or '"' not in s: continue
            for st in re.findall(r'"(?:[^"\\]|\\.)*"',s):
                if len(st)<40: continue
                seen=-1
                for m in rx.finditer(st):
                    if m.start()<seen: continue
                    a,b=max(0,m.start()-90),min(len(st),m.end()+90); seen=b
                    c=st[a:b]
                    if skip and skip.search(c): continue
                    print(f"{os.path.join(d,x)[4:]}:{k}: …{c}")
