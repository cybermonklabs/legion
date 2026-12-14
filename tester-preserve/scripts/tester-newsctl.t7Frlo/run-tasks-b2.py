import json, os, pathlib, re, subprocess
HEAD = "b2a1dc1b16b9d6cf369888f2031439030ae23429"
TREE = "cdc935c1f1025f204d02dc3934203d7e4404485b"
MARKERS = ['tasks-at-one-time', 'steps-read', 'step-waits-for-agent', 'later-version', 'cycle-refused', 'joined-concurrent', 'joined-start-after-own-pass', 'joined-initial-ancestry', 'joined-only-a-returned', 'joined-fix-ancestry', 'joined-tester-session', 'joined-review-sequence', 'joined-stale-rejected', 'joined-merge-gated', 'joined-post-fix-unattested', 'joined-merge-ready', 'joined-retro-start', 'joined-merger-start', 'joined-restart-replay', 'joined-old-one-task']
CONTROLS = [
    ("c-needs-nothing", "FAIL", "tasks-at-one-time"),
    ("rows-deleted", "UNKNOWN", "tasks-at-one-time"),
    ("node-task-deleted", "FAIL", "steps-read"),
    ("y-own-agent", "FAIL", "step-waits-for-agent"),
    ("v3-changes-g", "FAIL", "later-version"),
    ("cycle-cut", "FAIL", "cycle-refused"),
    ("joined-replay-state-lost", "FAIL", "joined-restart-replay"),
]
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
    print(text, end="", flush=True)
    if git("status", "--porcelain"):
        raise ValueError(name + ": source not restored")
    return p.returncode, text
out = pathlib.Path("/work/artifacts/tasks-b2")
out.mkdir(parents=True, exist_ok=True)
if git("rev-parse", "HEAD") != HEAD or git("rev-parse", "HEAD^{tree}") != TREE or git("status", "--porcelain"):
    raise ValueError("wrong or dirty source")
print("SOURCE", HEAD, "TREE", TREE, flush=True)
subprocess.run(["bun", "install", "--frozen-lockfile"], check=True)
rc, text = run("invalid-control", "not-a-control")
if rc != 2:
    raise ValueError("invalid control was not refused with exit 2")
print("INVALID-CONTROL-REFUSED", rc, flush=True)
rc, text = run("positive", None)
oks = re.findall(r"(?m)^ok ([a-z][a-z-]+)(?::|[, (]|$)", text)
found = [name for name in oks if name in MARKERS]
if rc != 0 or found != MARKERS or re.search(r"(?m)^(?:FAIL|UNKNOWN) ", text) or "tasks e2e: PASS" not in text:
    raise ValueError("positive did not establish every ordered scenario marker")
receipt = {"head":HEAD,"tree":TREE,"positive":{"exit":rc,"markers":found},"controls":{}}
(out / "receipt.json").write_text(json.dumps(receipt,indent=2)+"\n")
for control, kind, target in CONTROLS:
    rc, text = run(control, control)
    bad = re.findall(r"(?m)^(FAIL|UNKNOWN) ([a-z][a-z-]+)(?::|[, (]|$)", text)
    if rc != 1 or not bad or bad[0] != (kind,target):
        raise ValueError(control + ": wrong exit/first failure " + repr((rc,bad)))
    if re.search(r"(?m)^panic:|\[build failed\]|\[setup failed\]|FAIL prerequisites|FAIL control",text):
        raise ValueError(control + ": build, setup, panic, or mutation failure")
    if control == "joined-replay-state-lost":
        if "edited booted in packages/daemon/internal/workflow/resume.go before the build" not in text:
            raise ValueError("replay mutation application not proven")
        for marker in MARKERS[:MARKERS.index(target)]:
            if not re.search(r"(?m)^ok "+re.escape(marker)+r"(?::|[, (]|$)",text):
                raise ValueError("replay failed before "+marker)
    receipt["controls"][control] = {"exit":rc,"first_failure":list(bad[0]),"restored":True}
    (out / "receipt.json").write_text(json.dumps(receipt,indent=2)+"\n")
    print("QUALIFIED-CONTROL",control,kind,target,flush=True)
print("TASKS-B2-QUALIFIED",HEAD,flush=True)
