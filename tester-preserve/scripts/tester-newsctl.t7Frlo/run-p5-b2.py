import base64, hashlib, json, os, pathlib, subprocess
HEAD = "b2a1dc1b16b9d6cf369888f2031439030ae23429"
TREE = "cdc935c1f1025f204d02dc3934203d7e4404485b"
NAME = "TestARollbackAndItsRollForwardKeepEveryRecordOfTheWalk"
FILE = "packages/daemon/internal/store/migrations/20261204000201_waited_starts.up.sql"
OUT = pathlib.Path("/work/artifacts/p5-rollback-b2")
OUT.mkdir(parents=True,exist_ok=True)
def git(*args):
    return subprocess.check_output(["git",*args],text=True).strip()
def run(stage):
    command = ["go","test","-json","-count=1","-p=1","-parallel=1","-timeout=18m","-run","^"+NAME+"$","./internal/daemon/"]
    print("COMMAND",stage,json.dumps(command),flush=True)
    log = OUT/(stage+".jsonl")
    with log.open("w") as stream:
        p = subprocess.run(command,cwd="packages/daemon",env={**os.environ,"GOMAXPROCS":"2"},stdout=stream,stderr=subprocess.STDOUT)
    text = log.read_text()
    print(text,end="",flush=True)
    events = [json.loads(line) for line in text.splitlines() if line.startswith("{")]
    if not events or any(e.get("Action") in ("skip","build-fail") for e in events):
        raise ValueError(stage+": empty output, skip or failed build")
    if sum(e.get("Test")==NAME and e.get("Action")=="run" for e in events)!=1:
        raise ValueError(stage+": missing or repeated named test")
    said = "".join(e.get("Output","") for e in events if e.get("Test")==NAME)
    expected = "pass" if stage=="positive" else "fail"
    if p.returncode != (0 if expected=="pass" else 1) or sum(e.get("Test")==NAME and e.get("Action")==expected for e in events)!=1:
        raise ValueError(stage+": wrong test result/exit")
    if stage=="retained-version-row" and not ("step_wait_from" in text and "42703" in text):
        raise ValueError("wrong failure: not the missing waited-start columns on roll forward")
    return {"command":command,"exit":p.returncode,"target":NAME,"result":expected}
if git("rev-parse","HEAD")!=HEAD or git("rev-parse","HEAD^{tree}")!=TREE or git("status","--porcelain"):
    raise ValueError("wrong or dirty source")
print("SOURCE",HEAD,"TREE",TREE,flush=True)
receipt = {"head":HEAD,"tree":TREE,"positive":run("positive")}
patch = OUT/"retained-version-row.patch"
patch.write_bytes(base64.b64decode("ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2RhZW1vbi9pbnRlcm5hbC9zdG9yZS9taWdyYXRpb25zLzIwMjYxMjA0MDAwMjAxX3dhaXRlZF9zdGFydHMudXAuc3FsIGIvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL3N0b3JlL21pZ3JhdGlvbnMvMjAyNjEyMDQwMDAyMDFfd2FpdGVkX3N0YXJ0cy51cC5zcWwKLS0tIGEvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL3N0b3JlL21pZ3JhdGlvbnMvMjAyNjEyMDQwMDAyMDFfd2FpdGVkX3N0YXJ0cy51cC5zcWwKKysrIGIvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL3N0b3JlL21pZ3JhdGlvbnMvMjAyNjEyMDQwMDAyMDFfd2FpdGVkX3N0YXJ0cy51cC5zcWwKQEAgLTU2LDcgKzU2LDYgQEAKIC0tIGJlZ2luOwogLS0gYWx0ZXIgdGFibGUgaWYgZXhpc3RzIHBsYW5fdGFza3MgZHJvcCBjb2x1bW4gaWYgZXhpc3RzIHN0ZXBfd2FpdF9mcm9tLCBkcm9wIGNvbHVtbiBpZiBleGlzdHMgc3RhcnRfcmVwb3J0LAogLS0gICBkcm9wIGNvbHVtbiBpZiBleGlzdHMgc3RhcnRfdGFzaywgZHJvcCBjb2x1bW4gaWYgZXhpc3RzIHN0YXJ0X21vdmVkX2JhY2s7Ci0tLSBkZWxldGUgZnJvbSBzY2hlbWFfdmVyc2lvbiB3aGVyZSB2ZXJzaW9uID0gMjAyNjEyMDQwMDAyMDE7CiAtLSBjb21taXQ7CiBhbHRlciB0YWJsZSBwbGFuX3Rhc2tzCiAgIGFkZCBjb2x1bW4gc3RlcF93YWl0X2Zyb20gdGV4dCBub3QgbnVsbCBkZWZhdWx0ICcnLAo="))
if hashlib.sha256(patch.read_bytes()).hexdigest()!="825fe4ab84d9af2b39f22556eed6670bb2660e6eca5c9d07f072b2148ad73b93":
    raise ValueError("patch hash mismatch")
before = hashlib.sha256(pathlib.Path(FILE).read_bytes()).hexdigest()
subprocess.run(["git","apply","--check",str(patch)],check=True)
subprocess.run(["git","apply",str(patch)],check=True)
try:
    if git("diff","--name-only")!=FILE:
        raise ValueError("wrong mutation paths")
    receipt["control"] = run("retained-version-row")
finally:
    subprocess.run(["git","apply","-R",str(patch)],check=True)
    receipt["restored"] = hashlib.sha256(pathlib.Path(FILE).read_bytes()).hexdigest()==before and not git("status","--porcelain")
    (OUT/"receipt.json").write_text(json.dumps(receipt,indent=2)+"\n")
    print("RESTORED",receipt["restored"],flush=True)
    if not receipt["restored"]:
        raise ValueError("not restored")
print("P5-ROLLBACK-B2-QUALIFIED",HEAD,flush=True)
