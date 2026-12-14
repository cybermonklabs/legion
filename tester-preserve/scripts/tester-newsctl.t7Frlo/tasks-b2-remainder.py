import json, os, pathlib, re, subprocess
os.set_blocking(1,True)
os.set_blocking(2,True)
HEAD = "b2a1dc1b16b9d6cf369888f2031439030ae23429"
TREE = "cdc935c1f1025f204d02dc3934203d7e4404485b"
CONTROLS = [('y-own-agent', 'FAIL', 'step-waits-for-agent'), ('v3-changes-g', 'FAIL', 'later-version'), ('cycle-cut', 'FAIL', 'cycle-refused'), ('joined-replay-state-lost', 'FAIL', 'joined-restart-replay')]
def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()
def run(name, control):
    env = dict(os.environ)
    env.pop("TASKS_CONTROL", None)
    if control is not None:
        env["TASKS_CONTROL"] = control
    env["TASKS_EVIDENCE_DIR"] = str(out / (name + "-evidence"))
    log = out / (name + ".out")
    print("RUN", name, "TASKS_CONTROL", control, flush=True)
    with log.open("w") as stream:
        p = subprocess.run(["bash", "scripts/e2e/tasks.sh"], env=env, stdout=stream, stderr=subprocess.STDOUT)
    text = log.read_text()
    (out / (name + ".process.json")).write_text(json.dumps({"head":HEAD,"control":control,"exit":p.returncode})+"\n")
    for line in text.splitlines():
        if re.match(r"^(?:ok |FAIL |UNKNOWN |tasks e2e:)",line) or ("_test.go:" in line and '"time"' not in line):
            print(line[:900],flush=True)
    if git("status", "--porcelain"):
        raise ValueError(name + ": source not restored")
    return p.returncode, text
out = pathlib.Path("/work/artifacts/tasks-b2-remainder")
out.mkdir(parents=True, exist_ok=True)
if git("rev-parse", "HEAD") != HEAD or git("rev-parse", "HEAD^{tree}") != TREE or git("status", "--porcelain"):
    raise ValueError("wrong or dirty source")
print("SOURCE", HEAD, "TREE", TREE, flush=True)
subprocess.run(["bun", "install", "--frozen-lockfile"], check=True)
receipt = {"head":HEAD,"tree":TREE,"prior_run":"20261211T133408Z-b2a1dc1b16b9-eedc","prior_artifact_sha256":"bcf7fc08261dc188facc6bf4cd33eac87ae232b7c5d4d871808dc991cea5f94c","controls":{}}
def first_failure(text, rc, kind, target):
    bad=re.findall(r"(?m)^(FAIL|UNKNOWN) ([a-z][a-z-]+)(?::|[, (]|$)",text)
    if rc!=1 or not bad or bad[0]!=(kind,target):
        raise ValueError("wrong exit/first failure "+repr((rc,bad)))
    return bad
try:
    first_failure("",1,"FAIL","steps-read")
except ValueError:
    print("EMPTY-LOG-CONTROL refused",flush=True)
else:
    raise ValueError("empty log accepted")
for control, kind, target in CONTROLS:
    rc, text = run(control, control)
    bad = first_failure(text,rc,kind,target)
    if re.search(r"(?m)^panic:|\[build failed\]|\[setup failed\]|FAIL prerequisites|FAIL control",text):
        raise ValueError(control + ": build, setup, panic, or mutation failure")
    if control == "joined-replay-state-lost":
        if "edited booted in packages/daemon/internal/workflow/resume.go before the build" not in text:
            raise ValueError("replay mutation application not proven")
        if not re.search(r"(?m)^ok joined-concurrent(?::|[, (]|$)", text):
            raise ValueError("replay failed before the concurrent A/B state")
        if "the restart while a and b both run changed what" not in text:
            raise ValueError("replay did not fail at the specified first restart")
        for task in ("a", "b"):
            repeated = f"{task} step 1 starts 1 run ended; {task} step 1 starts 2 run open"
            if repeated not in text:
                raise ValueError("replay did not repeat " + task + "'s persisted run")
    receipt["controls"][control] = {"exit":rc,"first_failure":list(bad[0]),"restored":True}
    (out / "receipt.json").write_text(json.dumps(receipt,indent=2)+"\n")
    print("QUALIFIED-CONTROL",control,kind,target,flush=True)
print("TASKS-B2-QUALIFIED",HEAD,flush=True)
