import base64, hashlib, json, os, pathlib, subprocess, re
os.set_blocking(1,True)
os.set_blocking(2,True)
HEAD = 'dcd5cb503c0414d659c8c514bd14d91c007fffdb'
TREE = '5115dedc5c5c004a8ddf681a2854adfd0c72a76e'
STORE = ["TestMigrationStepWaitLeavesEveryTaskWaitingForNothing","TestMigrationWaitedStarts"]
DAEMON = "TestARollbackAndItsRollForwardKeepEveryRecordOfTheWalk"
NODEFAULT = 'ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2RhZW1vbi9pbnRlcm5hbC9zdG9yZS9taWdyYXRpb25zLzIwMjYxMjA0MDAwMjAxX3dhaXRlZF9zdGFydHMudXAuc3FsIGIvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL3N0b3JlL21pZ3JhdGlvbnMvMjAyNjEyMDQwMDAyMDFfd2FpdGVkX3N0YXJ0cy51cC5zcWwKLS0tIGEvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL3N0b3JlL21pZ3JhdGlvbnMvMjAyNjEyMDQwMDAyMDFfd2FpdGVkX3N0YXJ0cy51cC5zcWwKKysrIGIvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL3N0b3JlL21pZ3JhdGlvbnMvMjAyNjEyMDQwMDAyMDFfd2FpdGVkX3N0YXJ0cy51cC5zcWwKQEAgLTYzLDMgKzYzLDQgQEAKICAgYWRkIGNvbHVtbiBzdGFydF9yZXBvcnQgdGV4dCBub3QgbnVsbCBkZWZhdWx0ICcnLAogICBhZGQgY29sdW1uIHN0YXJ0X3Rhc2sgdGV4dCBub3QgbnVsbCBkZWZhdWx0ICcnLAogICBhZGQgY29sdW1uIHN0YXJ0X21vdmVkX2JhY2sgYm9vbGVhbiBub3QgbnVsbCBkZWZhdWx0IGZhbHNlOworYWx0ZXIgdGFibGUgcGxhbl90YXNrcyBhbHRlciBjb2x1bW4gc3RhcnRfcmVwb3J0IGRyb3AgZGVmYXVsdDsK'
RETAINED = 'ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2RhZW1vbi9pbnRlcm5hbC9zdG9yZS9taWdyYXRpb25zLzIwMjYxMjA0MDAwMjAxX3dhaXRlZF9zdGFydHMudXAuc3FsIGIvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL3N0b3JlL21pZ3JhdGlvbnMvMjAyNjEyMDQwMDAyMDFfd2FpdGVkX3N0YXJ0cy51cC5zcWwKLS0tIGEvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL3N0b3JlL21pZ3JhdGlvbnMvMjAyNjEyMDQwMDAyMDFfd2FpdGVkX3N0YXJ0cy51cC5zcWwKKysrIGIvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL3N0b3JlL21pZ3JhdGlvbnMvMjAyNjEyMDQwMDAyMDFfd2FpdGVkX3N0YXJ0cy51cC5zcWwKQEAgLTU2LDcgKzU2LDYgQEAKIC0tIGJlZ2luOwogLS0gYWx0ZXIgdGFibGUgaWYgZXhpc3RzIHBsYW5fdGFza3MgZHJvcCBjb2x1bW4gaWYgZXhpc3RzIHN0ZXBfd2FpdF9mcm9tLCBkcm9wIGNvbHVtbiBpZiBleGlzdHMgc3RhcnRfcmVwb3J0LAogLS0gICBkcm9wIGNvbHVtbiBpZiBleGlzdHMgc3RhcnRfdGFzaywgZHJvcCBjb2x1bW4gaWYgZXhpc3RzIHN0YXJ0X21vdmVkX2JhY2s7Ci0tLSBkZWxldGUgZnJvbSBzY2hlbWFfdmVyc2lvbiB3aGVyZSB2ZXJzaW9uID0gMjAyNjEyMDQwMDAyMDE7CiAtLSBjb21taXQ7CiBhbHRlciB0YWJsZSBwbGFuX3Rhc2tzCiAgIGFkZCBjb2x1bW4gc3RlcF93YWl0X2Zyb20gdGV4dCBub3QgbnVsbCBkZWZhdWx0ICcnLAo='
OUT = pathlib.Path("/work/artifacts/p5-h5")
OUT.mkdir(parents=True,exist_ok=True)
def git(*args):
    return subprocess.check_output(["git",*args],text=True).strip()
def run(stage, names, package, expect):
    command = ["go","test","-json","-count=1","-p=1","-parallel=1","-timeout=20m","-run","^("+"|".join(names)+")$",package]
    print("COMMAND",stage,json.dumps(command),flush=True)
    log = OUT/(stage+".jsonl")
    with log.open("w") as stream:
        p = subprocess.run(command,cwd="packages/daemon",env={**os.environ,"GOMAXPROCS":"2"},stdout=stream,stderr=subprocess.STDOUT)
    text = log.read_text()
    events = [json.loads(line) for line in text.splitlines() if line.startswith("{")]
    for e in events:
        if e.get("Action")=="output" and re.search(r"_test\.go:\d+:|--- (PASS|FAIL)", e.get("Output","")):
            print(e["Output"].rstrip()[:500],flush=True)
    if not events or any(e.get("Action") in ("skip","build-fail") for e in events) or re.search(r"\[build failed\]|\[setup failed\]|^panic:",text,re.M):
        raise ValueError(stage+": empty output, skip, panic or failed build")
    for n in names:
        if sum(e.get("Test")==n and e.get("Action")=="run" for e in events)!=1:
            raise ValueError(stage+": missing or repeated "+n)
        if sum(e.get("Test")==n and e.get("Action")==expect for e in events)!=1:
            raise ValueError(stage+": "+n+" did not "+expect)
    if p.returncode != (0 if expect=="pass" else 1):
        raise ValueError(stage+": wrong exit "+str(p.returncode))
    return {"command":command,"exit":p.returncode,"tests":names,"result":expect}, text
def mutated(stage, b64, names, package, check):
    patch = OUT/(stage+".patch"); patch.write_bytes(base64.b64decode(b64))
    subprocess.run(["git","apply","--check",str(patch)],check=True)
    subprocess.run(["git","apply",str(patch)],check=True)
    try:
        res, text = run(stage, names, package, "fail")
        check(text)
        return res
    finally:
        subprocess.run(["git","apply","-R",str(patch)],check=True)
        if git("status","--porcelain"):
            raise ValueError("not restored after "+stage)
        print("RESTORED",stage,flush=True)
if git("rev-parse","HEAD")!=HEAD or git("rev-parse","HEAD^{tree}")!=TREE or git("status","--porcelain"):
    raise ValueError("wrong or dirty source")
print("SOURCE",HEAD,"TREE",TREE,flush=True)
receipt = {"head":HEAD,"tree":TREE}
receipt["positive_store"], _ = run("positive-store", STORE, "./internal/store/", "pass")
receipt["positive_daemon"], _ = run("positive-daemon", [DAEMON], "./internal/daemon/", "pass")
def nodefault_check(text):
    # v95: both tests must reach and fail their post-migration task-d write with SQLSTATE 23502 for start_report,
    # after the existing rows survived the migration and their pre-write checks.
    for want in ("migration_20261204000200_test.go:92:","migration_20261204000201_test.go:119:"):
        hits=[l for l in text.splitlines() if want in l]
        if not hits or not any("start_report" in l and "23502" in l for l in hits):
            raise ValueError("no-default control did not fail at "+want+" with start_report 23502")
    earlier=re.findall(r"migration_20261204000200_test\.go:(\d+):|migration_20261204000201_test\.go:(\d+):",text)
    bad=[(a,b) for a,b in earlier if (a and int(a)<92) or (b and int(b)<119)]
    if bad:
        raise ValueError("no-default control failed at an earlier assertion: "+repr(bad))
receipt["control_no_default"] = mutated("no-default-start-report", NODEFAULT, STORE, "./internal/store/", nodefault_check)
def retained_check(text):
    if not ("step_wait_from" in text and "42703" in text):
        raise ValueError("retained-version-row failed for another reason")
receipt["control_retained_version_row"] = mutated("retained-version-row", RETAINED, [DAEMON], "./internal/daemon/", retained_check)
receipt["restored"] = not git("status","--porcelain")
(OUT/"receipt.json").write_text(json.dumps(receipt,indent=2)+"\n")
print("P5-H5-QUALIFIED",HEAD,flush=True)
