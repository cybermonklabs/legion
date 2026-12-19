import json, subprocess, sys
q = '''query($cursor:String){repository(owner:"cybermonklabs",name:"legion"){pullRequests(states:OPEN,first:30,after:$cursor){pageInfo{hasNextPage endCursor} nodes{number headRefName headRefOid baseRefName isDraft title changedFiles labels(first:10){nodes{name}} files(first:100){nodes{path}}}}}}'''
out=[]; cursor=None
while True:
    args=["gh","api","graphql","-f","owner=cybermonklabs","-f","query="+q]
    if cursor: args+=["-f","cursor="+cursor]
    for attempt in range(3):
        r=subprocess.run(args,capture_output=True,text=True)
        if r.returncode==0: break
    else:
        sys.exit("failed: "+r.stderr)
    d=json.loads(r.stdout)["data"]["repository"]["pullRequests"]
    out+=d["nodes"]
    if not d["pageInfo"]["hasNextPage"]: break
    cursor=d["pageInfo"]["endCursor"]
json.dump(out,open("open-prs.json","w"))
print(len(out), sum(1 for p in out if p["changedFiles"]>100))
