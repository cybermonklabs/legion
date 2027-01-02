import os,re,sys
B=os.environ["TMPDIR"]+"/ow/videos-ws/packages/envoy/internal/dispatch/api/"
F="""openapi_tables.go
legion/route_api_v2_projects_{key}_legion_board+get.go
asks/route_api_v2_asks+get.go
inbox/route_api_v1_inbox+get.go
inbox/route_api_v1_me_inbox_read+post.go
inbox/route_api_v1_me_replies+get.go
inbox/route_api_v2_me_inbox+get.go
inbox/route_api_v2_me_marks+patch.go
inbox/route_api_v2_me_threads+get.go
issues/route_api_v1_issues+post.go
issues/route_api_v1_issues_{key}+patch.go
issues/route_api_v1_issues_{key}_status-change+post.go
issues/route_api_v2_issues+post.go
issues/route_api_v2_issues_{key}+patch.go
issues/route_api_v2_projects_{key}_delivery-rank+post.go
issues/nodes/route_api_v2_issues_{key}_map+get.go
issues/issuekit/route_api_v1_issues_{key}+get.go
issues/lists/route_api_v1_issues+get.go
issues/lists/v2_issues.go
access/route_api_v1_projects_{key}_proven-sessions+put.go
access/route_api_v1_whoami+get.go
access/route_api_v2_me+get.go
access/route_api_v2_projects_{key}+patch.go
access/v2_projects.go""".split("\n")
keepL=re.compile(r'(one whose |entry of no |Repeat |scope=."p0.". A |live |any |one |under no |/v[12]/|no live |advances |by_|whole list of its own |counts a |names a |restates a |inherits a |a matching |\()$')
keepR=re.compile(r"^( id\b| ids\b|=|, resolved_priority|, labels|, urgency|, a title| null|, the issue's own|, left out|\(s\)| \((repeatable|P0|0-3)|'s issues| carries| no issue| a value| and no body| relation| row|,? priority_from|, parent| or restates| and restates|, or none\)| level| or urgency| is the \"? ?\+?)")
out=[];T={}
for f in F:
    t=open(B+f,encoding="utf8").read(); res=[];last=0
    for m in re.finditer(r'(?<![\w{/=-])(?:\b[Pp]riority|\bpriorities)\b(?![\w"]*=)',t):
        ls=t.rfind("\n",0,m.start())+1; le=t.find("\n",m.end()); line=t[ls:le]
        if line.strip().startswith("//") or '"' not in t[ls:m.start()]: continue
        flat=lambda s: re.sub(r'" \+\n\s*"',"",s)
        L=flat(t[max(0,m.start()-120):m.start()]); R=flat(t[m.end():m.end()+120])
        starts=t[m.start()-1]=='"'
        if starts and not re.match(r'( of | 0 | zero)',R): continue
        keep=bool(keepL.search(L) or keepR.match(R)) and not re.match(r' of (its own|1 to 3)',R)
        if m.group(0)=="priorities" and "the new issue advances" in R: keep=True
        out.append((keep,f.split("/")[-1],L[-70:].replace("\n"," "),m.group(0),R[:55].replace("\n"," ")))
        if not keep:
            res.append(t[last:m.end()]); last=m.end()
            w=m.group(0)
            if w=="priorities": res[-1]=res[-1][:-len(w)]+"priority levels"
            else: res[-1]+=" level"
    T[f]="".join(res)+t[last:]
for k in (False,True):
    print("=== KEPT" if k else "=== CHANGED")
    for o in out:
        if o[0]==k: print(f"{o[1][:34]}| {o[2]}[{o[3]}]{o[4]}")
if len(sys.argv)>1:
    for f,t in T.items(): open(B+f,"w",encoding="utf8").write(t)
