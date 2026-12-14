import base64, hashlib, json, os, pathlib, re, subprocess, zlib
os.set_blocking(1,True)
os.set_blocking(2,True)
HEAD="9db5fca49a48d56bf0ec8a0d217935083398e0e5"
TREE="8ac93abab5cf473d1b74522fb0c5afc4c8633d93"
DATA=json.loads(zlib.decompress(base64.b64decode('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')))
out=pathlib.Path("/work/artifacts/role-holders-h5")
out.mkdir(parents=True,exist_ok=True)
def git(*args):
    return subprocess.check_output(["git",*args],text=True).strip()
def events_of(text):
    rows=[json.loads(line) for line in text.splitlines() if line.startswith("{")]
    if not rows:
        raise ValueError("empty test output")
    return rows
try:
    events_of("")
except ValueError:
    print("EMPTY-OUTPUT-CONTROL refused",flush=True)
else:
    raise ValueError("empty test output accepted")
if git("rev-parse","HEAD")!=HEAD or git("rev-parse","HEAD^{tree}")!=TREE or git("status","--porcelain"):
    raise ValueError("wrong or dirty source")
if not os.environ.get("DISPATCH_TEST_DATABASE_URL"):
    raise ValueError("Postgres test DSN absent")
print("SOURCE",HEAD,"TREE",TREE,flush=True)
receipt={"head":HEAD,"tree":TREE,"positive":{},"controls":{}}
def run(label,package,pattern,positive,names=None,fragment=None):
    cmd=["go","test","-count=1","-json","-p=1","-parallel=1","-timeout=30m","-run",pattern,package]
    print("COMMAND",label,json.dumps(cmd),flush=True)
    with (out/(label+".jsonl")).open("w") as stream:
        p=subprocess.run(cmd,cwd="packages/envoy",stdout=stream,stderr=subprocess.STDOUT,env={**os.environ,"GOMAXPROCS":"2"})
    text=(out/(label+".jsonl")).read_text()
    (out/(label+".process.json")).write_text(json.dumps({"exit":p.returncode})+"\n")
    events=events_of(text)
    if any(e.get("Action") in ("skip","build-fail") for e in events) or re.search(r"(?m)^panic:|\[build failed\]|\[setup failed\]",text):
        raise ValueError(label+": skip/build/panic")
    wanted="pass" if positive else "fail"
    if (positive and p.returncode!=0) or (not positive and p.returncode!=1):
        raise ValueError(label+": wrong exit "+str(p.returncode))
    for name in names or []:
        if sum(e.get("Test")==name and e.get("Action")=="run" for e in events)!=1 or sum(e.get("Test")==name and e.get("Action")==wanted for e in events)!=1:
            raise ValueError(label+": missing test outcome "+name)
    if positive and any(e.get("Action")=="fail" for e in events):
        raise ValueError(label+": failed positive")
    if fragment and fragment not in text:
        raise ValueError(label+": missing consumer assertion "+fragment)
    rows=[e["Test"] for e in events if e.get("Test") and e.get("Action")==wanted]
    if not rows:
        raise ValueError(label+": no test result")
    result={"command":cmd,"exit":p.returncode,"rows":rows}
    receipt["positive" if positive else "controls"][label]=result
    (out/"receipt.json").write_text(json.dumps(receipt,indent=2)+"\n")
    print("QUALIFIED",label,"exit",p.returncode,"rows",len(rows),flush=True)
    for e in events:
        if e.get("OutputType")=="error" or (e.get("Test")=="TestTesterRoleHolderLegacyWireProbe" and e.get("Action")=="output" and "wire_probe_test.go:" in e.get("Output","")):
            print(e["Output"].strip(),flush=True)
    return result
store_pattern="^("+"|".join(DATA["store_names"])+")$"
run("store-positive","./internal/dispatch/store",store_pattern,True,DATA["store_names"])
probe=pathlib.Path("packages/envoy/internal/dispatch/api/zz_tester_role_wire_probe_test.go")
if probe.exists():
    raise ValueError("probe path already exists")
(out/"wire-probe.go.txt").write_text(DATA["probe"])
try:
    probe.write_text(DATA["probe"])
    api_pattern="^("+"|".join(DATA["api_names"])+")$"
    run("api-positive","./internal/dispatch/api",api_pattern,True,DATA["api_names"])
finally:
    probe.unlink()
run("v2-tour-replays","./internal/dispatch/api","^TestV2RouteTour$/^replays$",True,["TestV2RouteTour","TestV2RouteTour/replays"])
for label,package,name,fragment in [
 ("legacy-only","./internal/dispatch/api","TestV2RoleHolderSessionSetCarriesClaimAndWorksStep","want the three holders by session with the keyed tester working the step"),
 ("missing-mirror","./internal/dispatch/store","TestTheBySessionMigrationAddsTheNewTableAndMirrorTrigger","the trigger mirrored the release before's insert as role")]:
    if git("status","--porcelain"):
        raise ValueError("dirty before "+label)
    patch=out/(label+".patch")
    patch.write_text(DATA["patches"][label])
    subprocess.run(["git","apply","--check",str(patch)],check=True)
    subprocess.run(["git","apply",str(patch)],check=True)
    try:
        run(label,package,"^"+name+"$",False,[name],fragment)
    finally:
        subprocess.run(["git","apply","-R",str(patch)],check=True)
        if git("status","--porcelain"):
            raise ValueError("not restored after "+label)
        receipt["restored_after_"+label]=True
        (out/"receipt.json").write_text(json.dumps(receipt,indent=2)+"\n")
print("ROLE-HOLDERS-H5-QUALIFIED",HEAD,flush=True)
