# usage: mod.py <root packages/envoy> <list of files> [write]: puts each address of an issue's results behind apitest's two path helpers
import re,sys
root,files=sys.argv[1],[l.strip() for l in open(sys.argv[2])]
write=len(sys.argv)>3
SKIP=re.compile(r'testdata|v1_same_answers|route_switch|routes_v2_tour|route_callers|twobuild|as_of_equality|read_class_drive|module_checks|v1_member_bytes|version_read_back')
P=re.compile(r'"/api/v1/issues/"\s*\+\s*([A-Za-z_][\w.]*(?:\[[^\]]+\])?)\s*\+\s*"/results(\?[^"]*)?"')
n=0
for f in files:
    if SKIP.search(f): print("SUBJECT",f); continue
    s=open(root+"/"+f).read(); own="internal/dispatch/api/apitest/" in f and "/testserver/" not in f
    def one(m):
        global n
        before=s[max(0,m.start()-260):m.start()]
        verbs=re.findall(r'http\.Method(Get|Post)|"(GET|POST)"',before[before.rfind("\n\n")+1:])
        verb=(next(v for v in verbs[-1] if v).upper() if verbs else "?")
        name={"GET":"ChecksPath","POST":"ResultsPath"}.get(verb,"??")
        n+=1
        new=("" if own else "apitest.")+f"{name}({m.group(1)})"+(f'+"{m.group(2)}"' if m.group(2) else "")
        line=s.count("\n",0,m.start())+1
        print(f"{f.split('dispatch/')[-1]}:{line}: {verb} {new}")
        return new
    t=P.sub(one,s)
    if write and t!=s: open(root+"/"+f,"w").write(t)
print("changed",n)
