import json,subprocess,collections,re
R="cybermonklabs/legion"
def gh(*a):
    return subprocess.run(["gh","api","--allow-escape-sequences",*a],capture_output=True,text=True,timeout=90).stdout
ids=[l.split("\t")[0] for l in open("/legion/scratch/tmp/rq/f2.tsv")][:1]
wf=json.loads(gh(f"repos/{R}/actions/runs/{ids[0]}"))["workflow_id"]
runs=[]
for p in (1,2):
    runs+=json.loads(gh(f"repos/{R}/actions/workflows/{wf}/runs?status=failure&per_page=50&page={p}"))["workflow_runs"]
W={"awareness":r"--- FAIL: TestAwarenessClientsThatLeaveFreeTheRoomsBoundAtOnce","asks":r"--- FAIL: TestTwoServersAnswerAnAsksKeptCountAsALiveReadAfterEachWrite","anyshutdown":r"shutdown document service: context deadline exceeded","inturn61":r"TestTwoBuildsAnswerQuestionsInTurnAsTheOlderAlone\"?\]? took","steps258":r"✘.*steps\.e2e\.ts:258","caret133":r"✘.*unread-caret-remote\.e2e\.ts:133","issuelist":r"FAIL: //packages/envoy/cmd/dispatch:dispatch_issue_list_test"}
hit=collections.defaultdict(list);n=0
for r in runs[:60]:
    try: jobs=[j for j in json.loads(gh(f"repos/{R}/actions/runs/{r['id']}/jobs?per_page=30"))["jobs"] if j["conclusion"]=="failure" and "arger" in j["name"]]
    except Exception as e: print("skip",r["id"],e); continue
    for j in jobs:
        log=gh(f"repos/{R}/actions/jobs/{j['id']}/logs")
        if not log: print("no log",j["id"]); continue
        n+=1
        for k,p in W.items():
            if re.search(p,log): hit[k].append(f"{r['head_branch']}@{r['created_at'][5:16]} {r['head_sha'][:8]}")
print("logs read",n,"from",runs[min(59,len(runs)-1)]["created_at"],"to",runs[0]["created_at"])
for k in W: print(len(hit[k]),k,hit[k][:8])
