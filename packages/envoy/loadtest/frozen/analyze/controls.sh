#!/usr/bin/env bash
# analyze/controls.sh <run dir>: holds each control of the run to its expected failure, the EXPECT lines
# of the run's run.conf (params-frozen.conf: the test and the assertion its original failed at, its
# build line and where they come from). For each control and each of its parts whose newest Job has
# ended (ends/<job>.json, its log kept at keep/<job>/pod.log), it prints one line:
#   MATCH              the control built and failed at its expected test and assertion, and nowhere else;
#   BUILD-ERROR        it did not build (its build line is missing, or the log names a build failure);
#   NO-FAILURE         it built and nothing of it failed;
#   DIFFERENT-FAILURE  it failed, but not at the expected assertion, or also at another test;
#   NO-VERDICT         its failure could not be read (gate-record.py could not evaluate its tree).
#   NO-READING         its Job gave no reading of the expected verdict, so it shows nothing about the control.
# A part with no ended Job is named and judged at no verdict. Exits 1 when any line is not MATCH, 2 on
# a broken input. The c-page verdicts come from CPAGE_ANALYZER (step2-m9/page/analyze_v29.py), the
# gate's record from GATE_RECORD (step1-m9/gate-record.py) over the control's tree (REPO_GIT) and the
# test.log in its Job's kept artifacts. A playwright EXPECT line may give "line_re", a regex its error line
# must match in place of the literal "line", where the message holds a value the test draws at random.
set -uo pipefail
run=${1:?usage: analyze/controls.sh <run dir>}
[ -f "$run/run.conf" ] || { echo "controls.sh: $run has no run.conf" >&2; exit 2; }
# run.conf names its files under ${FROZEN:?}/inputs.
export FROZEN=$(cd "$(dirname "$0")/.." && pwd)
exec python3 - "$run" << 'PY'
import json, os, re, subprocess, sys, tarfile, tempfile

run = sys.argv[1]
conf = open(os.path.join(run, "run.conf"), encoding="utf-8").read().splitlines()
expects = [json.loads(l[len("# EXPECT "):]) for l in conf if l.startswith("# EXPECT ")]
if not expects:
    print(f"controls.sh: {run}/run.conf holds no EXPECT line", file=sys.stderr)
    sys.exit(2)
analyzer = os.environ.get("CPAGE_ANALYZER", os.path.join(os.environ["FROZEN"], "inputs/step2-m9/page/analyze_v29.py"))
gate_record = os.environ.get("GATE_RECORD", os.path.join(os.environ["FROZEN"], "inputs/step1-m9/gate-record.py"))
repo = os.environ.get("REPO_GIT", "/legion/repos/github.com/cybermonklabs/legion/.git")

def param(name):
    out = subprocess.run(["bash", "-c", f'set -a; . "$1"; printf %s "${{{name}:-}}"', "_", os.path.join(run, "run.conf")],
                         capture_output=True, text=True)
    return out.stdout

newest = {}
try:
    for line in open(os.path.join(run, "submitted.jsonl"), encoding="utf-8"):
        if line.strip():
            entry = json.loads(line)
            newest[entry["id"]] = entry["job"]
except FileNotFoundError:
    pass

BUILD_FAILED = re.compile(r"\[build failed\]|\[setup failed\]|: undefined: |: cannot use |: syntax error|FAILED TO BUILD|"
                          r"^ERROR: .*(Compiling|GoCompilePkg|GoLink|failed to build)|Build did NOT complete successfully", re.M)

def go(text, e):
    if BUILD_FAILED.search(text):
        return "BUILD-ERROR", BUILD_FAILED.search(text).group(0)
    failing = sorted(set(re.findall(r"^--- FAIL: (\S+)", text, re.M)))
    if not failing and not re.search(r"^\s*--- FAIL: ", text, re.M):
        return "NO-FAILURE", "no --- FAIL line"
    file, message = e["line"].split(": ", 1)
    others = [t for t in failing if t not in e["test"].split(",")]
    if others:
        return "DIFFERENT-FAILURE", f"another test failed: {' '.join(others)}"
    if not re.search(re.escape(file) + r":\d+: .*" + re.escape(message), text):
        return "DIFFERENT-FAILURE", f"no {file}:<n>: ...{message} line"
    required = e.get("required_reader_line")
    if required is not None:
        reader = e.get("required_reader")
        if not reader or f" as {reader} " not in required:
            return "DIFFERENT-FAILURE", "the required reader witness does not identify its reader"
        witness_file, witness_message = required.split(": ", 1)
        if not re.search(re.escape(witness_file) + r":\d+: .*" + re.escape(witness_message), text):
            return "DIFFERENT-FAILURE", f"no required reader {reader} line: {required}"
    return "MATCH", f"{' '.join(failing) or e['test']} at {e['line']}"

def scoped(text, e):
    rx = re.compile(e["scope"])
    return [l[rx.match(l).end():] for l in text.splitlines() if rx.match(l)]

TAGS = re.compile(r"(\s+@\S+)+\s*$")

def playwright(text, e):
    if not re.search(e["built"], text, re.M):
        return "BUILD-ERROR", f"no line {e['built']}"
    lines = scoped(text, e)
    failed = [TAGS.sub("", m.group(1)).strip() for l in lines for m in [re.match(r"\s+\d+\) \[[^\]]+\] › \S+ › (.*)$", l)] if m]
    if not failed and not any(re.search(r"^\s+\d+ failed", l) for l in lines):
        return "NO-FAILURE", "no failed test in its lines"
    others = [t for t in failed if e["test"] not in t]
    if others:
        return "DIFFERENT-FAILURE", f"another test failed: {others[0]}"
    want = e.get("line_re")
    hit = next((l for l in lines if (re.search(want, l) if want else e["line"] in l)), None)
    if hit is None:
        return "DIFFERENT-FAILURE", f"no line holding {want or e['line']}"
    return "MATCH", f"{e['test']}: {hit.strip()}"

def query(text, e):
    if not re.search(e["built"], text, re.M):
        return "BUILD-ERROR", f"no line {e['built']}"
    if any(e["line"] in l for l in scoped(text, e)):
        return "MATCH", f"{e['test']} hold {e['line']}"
    return "NO-FAILURE", f"{e['test']} without {e['line']}"

NOT_READ = ("pass", "judges nothing (no timed first save)")

def verdicts(text, log, e):
    if not re.search(e["built"], text, re.M):
        return "BUILD-ERROR", f"no line {e['built']}"
    out = subprocess.run([sys.executable, analyzer, log], capture_output=True, text=True)
    try:
        v = json.loads(out.stderr)
    except ValueError:
        return "DIFFERENT-FAILURE", f"the analyzer gave no verdicts (exit {out.returncode})"
    label = re.compile(e["test"])
    read = {k: x for k, x in v.items() if label.search(k.split("|")[0]) and isinstance(x, str) and x not in NOT_READ
            and not k.endswith(("|first", "|click_median", "|marks"))}
    unread = [f"{k} {x}" for k, x in sorted(read.items()) if x.startswith("no reading") and re.search(e["line"], k)]
    if unread:
        return "NO-READING", ", ".join(unread)
    if not read:
        return "NO-FAILURE", "every verdict of its labels passed"
    if not any(x == "fail" and re.search(e["line"], k) for k, x in read.items()):
        return ("NO-FAILURE" if set(read.values()) <= {"noisy", "new-job"} else "DIFFERENT-FAILURE"), \
            "no fail matching " + e["line"] + ": " + ", ".join(f"{k} {x}" for k, x in sorted(read.items()))
    others = [f"{k} {x}" for k, x in sorted(read.items()) if not re.search(e["allowed"], k)]
    if others:
        return "DIFFERENT-FAILURE", "also not passed: " + ", ".join(others)
    return "MATCH", ", ".join(f"{k} {x}" for k, x in sorted(read.items()))

def gate(text, job, e):
    if BUILD_FAILED.search(text):
        return "BUILD-ERROR", BUILD_FAILED.search(text).group(0)
    if re.search(r"^//\S+\s+FAILED in", text, re.M):
        return "DIFFERENT-FAILURE", "its Bazel target failed"
    name = e["control"].split("-", 1)[1]
    commit = None
    for line in open(param("STEP1_CONTROLS"), encoding="utf-8"):
        f = line.split()
        if len(f) >= 3 and f[1] == name:
            commit = f[2]
    if not commit:
        return "DIFFERENT-FAILURE", f"STEP1_CONTROLS names no commit for {name}"
    with tempfile.TemporaryDirectory() as tmp:
        tree = os.path.join(tmp, "tree")
        os.mkdir(tree)
        subprocess.run(f'git --git-dir="{repo}" archive {commit} .github/scripts/ci-targets packages/envoy/internal/dispatch/api | tar -x -C "{tree}"',
                       shell=True, check=True)
        first = subprocess.run([sys.executable, gate_record, tree], capture_output=True, text=True)
        target = re.search(r"^GATE-RECORD target //packages/envoy/internal/dispatch/api:(\S+)", first.stdout, re.M)
        if not target:
            return "NO-VERDICT", "gate-record.py: " + (first.stderr.strip().splitlines() or ["no target line"])[-1]
        arts = os.path.join(run, "keep", job, "gcs", "artifacts.tar.gz")
        log = None
        if target and os.path.exists(arts):
            with tarfile.open(arts) as t:
                for m in t.getmembers():
                    if m.name.endswith(f"/testlogs/packages/envoy/internal/dispatch/api/{target.group(1)}/test.log"):
                        t.extract(m, tmp, filter="data")
                        log = os.path.join(tmp, m.name)
        if not log:
            return "DIFFERENT-FAILURE", f"no test.log of {target.group(1) if target else 'its target'} in {arts}"
        record = subprocess.run([sys.executable, gate_record, tree, log], capture_output=True, text=True).stdout
    if "GATE-RECORD PASS" in record:
        return "NO-FAILURE", "GATE-RECORD PASS"
    if e["line"] in record:
        return "MATCH", e["line"]
    return "DIFFERENT-FAILURE", " | ".join(l for l in record.splitlines() if "FAIL" in l) or "no GATE-RECORD FAIL line"

judged = bad = 0
for e in expects:
    if not e["parts"]:
        print(f"{e['control']}: no part runs it")
        continue
    for part in e["parts"]:
        job = newest.get(part)
        end = os.path.join(run, "ends", f"{job}.json") if job else None
        if not end or not os.path.exists(end):
            print(f"{e['control']} {part}: no ended Job, no verdict")
            continue
        log = os.path.join(run, "keep", job, "pod.log")
        text = open(log, encoding="utf-8", errors="replace").read() if os.path.exists(log) else ""
        kind = e["kind"]
        if not text:
            verdict, why = "DIFFERENT-FAILURE", f"no kept log {log}"
        elif kind == "go":
            verdict, why = go(text, e)
        elif kind == "playwright":
            verdict, why = playwright(text, e)
        elif kind == "query":
            verdict, why = query(text, e)
        elif kind == "verdicts":
            verdict, why = verdicts(text, log, e)
        elif kind == "gate":
            verdict, why = gate(text, job, e)
        else:
            print(f"controls.sh: {e['control']} has the unknown kind {kind}", file=sys.stderr)
            sys.exit(2)
        judged += 1
        bad += verdict != "MATCH"
        print(f"{verdict} {e['control']} {part} {job}: {why}")
print(f"controls.sh: {judged} judged, {judged - bad} MATCH")
sys.exit(1 if bad else 0)
PY
