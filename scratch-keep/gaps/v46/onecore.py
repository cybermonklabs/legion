"""All broken builds of a list in one binary: each broken function is a copy, and NATIVECLIENT_BROKEN picks one.
onebinary.py own|core|all : writes ob/o.json (overlay), ob/ids.json, ob/apart.json (edits outside a function)."""
import json,os,re,sys
root="/legion/scratch/tmp/infra9024-r12.Vz7asB/box/"; N="packages/envoy/nativeclient/"; G="/legion/scratch/tmp/core62/gaps"; S=G+"/v46/one"; SNAP=root+N
os.makedirs(S,exist_ok=True)
CORE=("follows","inbox","mailbox","mailcore","mailjudge","coverage")
listfile=sys.argv[2] if len(sys.argv)>2 else "/legion/scratch/tmp/core62/builds-loop.json"
B=json.load(open(listfile)); skip=set(sys.argv[3:])
isCore=lambda b:any(e["file"].split("/")[-1].startswith(CORE) for e in b["edits"])
B=[b for b in B if b["id"] not in skip and (sys.argv[1]=="all" or isCore(b)==(sys.argv[1]=="core"))]
src={}
def text(f):
    if f not in src: src[f]=open(SNAP+f.split("/")[-1]).read()
    return src[f]
HEAD=re.compile(r"^func (\((\w+) [^)]*\) )?(\w+)(\[[^\]]*\])?\(",re.M)
def closing(t,i):
    d=0
    while True:
        d+=(t[i]=="(")-(t[i]==")"); i+=1
        if d==0: return i
def functions(t):
    for m in HEAD.finditer(t):
        line=t.index("\n",m.start()); one=t[m.start():line].rstrip().endswith("}") and "{" in t[m.start():line]
        end=line if one else t.index("\n}\n",m.start())+2
        yield m,m.start(),end
def split(p):
    out,d,cur=[],0,""
    for c in p:
        d+=(c in "([{")-(c in ")]}")
        if c=="," and d==0: out.append(cur); cur=""
        else: cur+=c
    return [x.strip() for x in out+[cur] if x.strip()]
heads={}; copies={}; apart=[]; ids=[]
for n,b in enumerate(B):
    parts={}
    for e in b["edits"]:
        t=text(e["file"]); assert t.count(e["old"])==1,(b["id"],e["file"])
        at=t.index(e["old"]); f=[x for x in functions(t) if x[1]<=at and at+len(e["old"].rstrip("\n"))<=x[2]+1]
        if not f: parts=None; break
        k=(e["file"],f[0][1]); parts.setdefault(k,(f[0],t[f[0][1]:f[0][2]]+"\n"))
        body=parts[k][1]
        if body.count(e["old"])!=1: parts=None; break
        parts[k]=(f[0],body.replace(e["old"],e["new"]))
    if parts is None or any(not v[1].startswith("func") for v in parts.values()): apart.append(b["id"]); continue
    ids.append({"id":b["id"],"case":b["case"]})
    for (file,start),(f,body) in parts.items():
        m=f[0]; name=m.group(3); new=f"{name}__{n}"
        i=body.index(name+(m.group(4) or "")+"("); body=body[:i]+new+body[i+len(name):]
        t=text(file); o=m.end()-1; c=closing(t,o); params=split(t[o+1:c-1])
        args=", ".join(p.split()[0]+("..." if "..." in p.split(" ",1)[-1][:3] else "") for p in params)
        brace=t.index("{",c) if "interface{" not in t[c:t.index("\n",c)] else None
        while t[c:brace].count("(")!=t[c:brace].count(")"): brace=t.index("{",brace+1)
        res=t[c:brace].strip(); tp=m.group(4); tp="["+", ".join(x.split()[0] for x in split(tp[1:-1]))+"]" if tp else ""
        call=(m.group(2)+"." if m.group(2) else "")+new+tp+f"({args})"
        guard=f' if broken == "{b["id"]}" {{ '+(f"return {call}" if res else f"{call}; return")+" };"
        heads.setdefault(file,{}).setdefault(brace+1,[]).append(guard); copies.setdefault(file,[]).append(body)
rep={root+N+f:SNAP+f for f in os.listdir(SNAP)}
for file in heads:
    t=text(file)
    for at in sorted(heads[file],reverse=True): t=t[:at]+"".join(heads[file][at])+t[at:]
    p=f"{S}/{file.split('/')[-1]}"; open(p,"w").write(t+"\n"+"\n".join(copies[file])); rep[root+file]=p
open(S+"/zz_broken.go","w").write('package nativeclient\n\nimport "os"\n\nvar broken = os.Getenv("NATIVECLIENT_BROKEN")\n')
rep[root+N+"zz_broken.go"]=S+"/zz_broken.go"
json.dump({"Replace":rep},open(S+"/o.json","w")); json.dump(ids,open(S+"/ids.json","w")); json.dump(apart,open(S+"/apart.json","w"))
print(len(ids),"in one binary; apart:",apart)
