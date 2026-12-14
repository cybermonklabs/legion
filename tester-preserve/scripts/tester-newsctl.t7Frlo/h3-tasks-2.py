import json, os, pathlib, re, subprocess
os.set_blocking(1,True)
os.set_blocking(2,True)
HEAD = '0307131bccaf9e9a236aee9e0901a2fb2acbaa78'
TREE = '064bc913e1c3c7ff950015098f4f2017931d47fc'
LABEL = 'h3-tasks-2'
MARKERS = ['tasks-at-one-time', 'steps-read', 'step-waits-for-agent', 'later-version', 'cycle-refused', 'joined-concurrent', 'joined-start-after-own-pass', 'joined-initial-ancestry', 'joined-only-a-returned', 'joined-fix-ancestry', 'joined-tester-session', 'joined-review-sequence', 'joined-stale-rejected', 'joined-merge-gated', 'joined-post-fix-unattested', 'joined-merge-ready', 'joined-retro-start', 'joined-merger-start', 'joined-restart-replay', 'joined-old-one-task']
CONTROLS = [('joined-shared-agent', 'FAIL', 'joined-concurrent'), ('joined-needs-attested', 'FAIL', 'joined-start-after-own-pass'), ('joined-first-need-only', 'FAIL', 'joined-initial-ancestry'), ('joined-return-both', 'FAIL', 'joined-only-a-returned'), ('joined-old-rejoin', 'FAIL', 'joined-fix-ancestry'), ('joined-tester-new-session', 'FAIL', 'joined-tester-session'), ('joined-review-early', 'FAIL', 'joined-review-sequence'), ('joined-stale-evidence', 'FAIL', 'joined-stale-rejected')]
SOURCE_EDITS = ['joined-merge-never', 'joined-merger-start-lost', 'joined-needs-attested', 'joined-old-pass-attests', 'joined-own-pass-is-attested', 'joined-replay-state-lost', 'joined-retro-start-lost', 'joined-return-both', 'joined-review-early', 'joined-tester-new-session']
RUN_POSITIVE = False
JOINED = [m for m in MARKERS if m.startswith("joined-")]
def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()
out = pathlib.Path("/work/artifacts") / LABEL
out.mkdir(parents=True, exist_ok=True)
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
    tail = [l for l in text.splitlines() if re.match(r"(ok |FAIL|UNKNOWN|tasks e2e|\s*control )", l)]
    print("\n".join(tail[-60:]), flush=True)
    (out / (name + ".process.json")).write_text(json.dumps({"exit": p.returncode}) + "\n")
    if git("status", "--porcelain"):
        raise ValueError(name + ": source not restored")
    return p.returncode, text
if git("rev-parse", "HEAD") != HEAD or git("rev-parse", "HEAD^{tree}") != TREE or git("status", "--porcelain"):
    raise ValueError("wrong or dirty source")
print("SOURCE", HEAD, "TREE", TREE, flush=True)
subprocess.run(["bun", "install", "--frozen-lockfile"], check=True, stdout=subprocess.DEVNULL)
receipt = {"head": HEAD, "tree": TREE, "label": LABEL, "controls": {}}
rc, text = run("invalid-control", "not-a-control")
if rc != 2:
    raise ValueError("invalid control was not refused with exit 2")
receipt["invalid_control_exit"] = rc
print("INVALID-CONTROL-REFUSED", rc, flush=True)
if RUN_POSITIVE:
    rc, text = run("positive", None)
    oks = re.findall(r"(?m)^ok ([a-z][a-z-]+)(?::|[, (]|$)", text)
    found = [name for name in oks if name in MARKERS]
    if rc != 0 or found != MARKERS or re.search(r"(?m)^(?:FAIL|UNKNOWN) ", text) or "tasks e2e: PASS" not in text:
        raise ValueError("positive did not establish every ordered scenario marker: rc=%s found=%s" % (rc, found))
    receipt["positive"] = {"exit": rc, "markers": found}
    (out / "receipt.json").write_text(json.dumps(receipt, indent=2) + "\n")
    print("POSITIVE-QUALIFIED", len(found), flush=True)
for control, kind, target in CONTROLS:
    rc, text = run(control, control)
    bad = re.findall(r"(?m)^(FAIL|UNKNOWN) ([a-z][a-z-]+)(?::|[, (]|$)", text)
    if rc != 1 or not bad or bad[0] != (kind, target):
        print("CONTROL-NOT-QUALIFIED", control, repr((rc, bad[:3])), flush=True)
        receipt["controls"][control] = {"exit": rc, "first_failure": [list(b) for b in bad[:3]], "qualified": False}
        (out / "receipt.json").write_text(json.dumps(receipt, indent=2) + "\n")
        continue
    if re.search(r"(?m)^panic:|\[build failed\]|\[setup failed\]|FAIL prerequisites|FAIL control", text):
        raise ValueError(control + ": build, setup, panic, or mutation failure")
    if control in SOURCE_EDITS and not re.search(r"(?m)^\s*control " + re.escape(control) + r": edited \S+ in \S+ before the build", text):
        raise ValueError(control + ": source edit application not proven")
    if target in JOINED:
        for marker in JOINED[:JOINED.index(target)]:
            if not re.search(r"(?m)^ok " + re.escape(marker) + r"(?::|[, (]|$)", text):
                raise ValueError(control + ": failed before " + marker)
    receipt["controls"][control] = {"exit": rc, "first_failure": list(bad[0]), "restored": True, "qualified": True}
    (out / "receipt.json").write_text(json.dumps(receipt, indent=2) + "\n")
    print("QUALIFIED-CONTROL", control, kind, target, flush=True)
if not all(v.get("qualified") for v in receipt["controls"].values()) or len(receipt["controls"]) != len(CONTROLS):
    raise ValueError("not every control qualified: " + json.dumps(receipt["controls"]))
print("TASKS-H3-QUALIFIED", LABEL, HEAD, flush=True)
