import json,subprocess,collections,re,sys
R="cybermonklabs/legion"
def gh(*a):
    r=subprocess.run(["gh","api","--allow-escape-sequences",*a],capture_output=True,text=True,timeout=60); return r.stdout
by=collections.defaultdict(list)
rows=[l.rstrip("\n").split("\t") for l in open("/legion/scratch/tmp/rq/f2.tsv")][:30]
for id,n,ev,b,t,c in rows:
    try:
        jobs=[j for j in json.loads(gh(f"repos/{R}/actions/runs/{id}/jobs?per_page=30"))["jobs"] if j["conclusion"]=="failure"]
    except Exception as e: print("skip",id,e); continue
    for j in jobs:
        log=gh(f"repos/{R}/actions/jobs/{j['id']}/logs")
        names=set(re.findall(r"--- FAIL: (Test\w+)(?:/|\s)",log))|set(re.findall(r"slow test case: \S+ (\S+) took",log))|set("target "+x for x in re.findall(r"Z (?:\x1b\[[0-9;]*m)*FAIL: (//\S+)",log))
        for x in names: by[x].append(f"{b}@{t[11:16]}")
        print(len(log),b,t,len(names),flush=True)
for k,v in sorted(by.items(),key=lambda x:-len(x[1])):
    if len(v)>1 or re.search("V2Issue|ARestoreWhose|ComposedW|AgreementsOfTwo|ShutdownAtADep|issue_list|documents_test",k): print(len(v),k,v[:5])
