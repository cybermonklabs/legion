import json, subprocess, sys
prs=json.load(open("open-prs.json"))
big={p["number"]:p for p in prs if p["changedFiles"]>len(p["files"]["nodes"])}
# cursor state: start after first 100 via endCursor unknown -> refetch with pageInfo
state={n:None for n in big}  # None = start from beginning
allfiles={n:[] for n in big}
pending=list(big)
unknown=set()
while pending:
    batch=pending[:8]; pending=pending[8:]
    parts=[]
    for i,n in enumerate(batch):
        after=f',after:"{state[n]}"' if state[n] else ''
        parts.append(f'p{i}:pullRequest(number:{n}){{number files(first:100{after}){{pageInfo{{hasNextPage endCursor}} nodes{{path}}}}}}')
    q='{repository(owner:"cybermonklabs",name:"legion"){'+' '.join(parts)+'}}'
    for a in range(3):
        r=subprocess.run(["gh","api","graphql","-f","owner=cybermonklabs","-f","query="+q],capture_output=True,text=True)
        if r.returncode==0: break
    else: sys.exit(r.stderr)
    d=(json.loads(r.stdout).get("data") or {}).get("repository") or {}
    for i,n in enumerate(batch):
        f=(d.get(f"p{i}") or {}).get("files")
        if f is None:
            unknown.add(n); continue
        allfiles[n]+= [x["path"] for x in f["nodes"]]
        if f["pageInfo"]["hasNextPage"]:
            state[n]=f["pageInfo"]["endCursor"]; pending.append(n)
for p in prs:
    if p["number"] in unknown: p["allfiles"]=None
    elif p["number"] in allfiles: p["allfiles"]=allfiles[p["number"]]
    else: p["allfiles"]=[x["path"] for x in p["files"]["nodes"]]
json.dump(prs,open("open-prs-full.json","w"))
print("done", sum(len(v) for v in allfiles.values()), "unknown", sorted(unknown))
