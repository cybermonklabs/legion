import base64, hashlib, json, os, pathlib, re, subprocess, zlib
os.set_blocking(1,True)
os.set_blocking(2,True)
HEAD="6ba758133c28d956ad42af2a792aa0411f063d90"
TREE="70b8cb31860ab5619d110b21b73076fb82c3ac3d"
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
