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
gate_record = os.environ.get("GATE_RECORD", os.path.join(os.environ["FROZEN"], "step1/gate-record.py"))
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

def unframe_go_output(text):
    output, in_error, escaped = [], False, False
    for index, char in enumerate(text):
        if escaped:
            output.append(char)
            escaped = False
            continue
        if char == "\x1b":
            output.append(char)
            escaped = True
        elif char == "\x16":
            if in_error or (index > 0 and text[index - 1] != "\n"):
                raise ValueError("misplaced Go test frame marker")
        elif char == "\x0f":
            if in_error or (index > 0 and text[index - 1] != "\n"):
                raise ValueError("misplaced Go test error marker")
            in_error = True
        elif char == "\x0e":
            if not in_error or (index + 1 < len(text) and text[index + 1] != "\n"):
                raise ValueError("misplaced Go test error terminator")
            in_error = False
        else:
            output.append(char)
    if in_error:
        raise ValueError("unterminated Go test error")
    return "".join(output)

def go(text, e):
    try:
        text = unframe_go_output(text)
    except ValueError as error:
        return "DIFFERENT-FAILURE", str(error)
    if BUILD_FAILED.search(text):
        return "BUILD-ERROR", BUILD_FAILED.search(text).group(0)
    failing = re.findall(r"^\s*--- FAIL: (\S+)", text, re.M)
    if not failing:
        return "NO-FAILURE", "no --- FAIL line"
    file, message = e["line"].split(": ", 1)
    named = set(e["test"].split(","))
    others = sorted({test for test in failing if test.split("/", 1)[0] not in named})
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
    if e["control"] == "step1-ckept-1" or (
        e["control"] in ("step1-ckept-2", "step1-ckept-3") and "want its Q, 4 (Q(NULL) = 2)" in message
    ):
        active, actual = None, []
        clone = re.compile(r"storetest: dispatch_test_(?:run_)?[a-f0-9_]+ cloned from dispatch_shared_v[0-9]+_[a-f0-9_]+ in [0-9.]+(?:ns|µs|ms|s)")
        for line in text.splitlines():
            frame = re.match(r"^(?:=== (?:RUN|CONT|NAME)\s+|\s*--- (?:FAIL|PASS|SKIP): )(\S+)", line)
            if frame:
                active = frame[1]
            diagnostic = re.match(r"^\s*([\w.-]+\.go):\d+: (.*)$", line)
            if diagnostic and not clone.fullmatch(diagnostic[2]):
                actual.append((active, diagnostic[1], diagnostic[2]))
        runs = sorted(re.findall(r"^=== RUN\s+(\S+)", text, re.M))
        terminals = sorted(re.findall(r"^\s*--- (FAIL|PASS|SKIP): (\S+)", text, re.M))
        if e["control"] == "step1-ckept-1":
            case = "TestTheWorkerKeepsQOfRefs"
            nodes = [case, case + "/insert"]
            if runs != sorted(nodes) or terminals != sorted(("FAIL", test) for test in nodes):
                return "DIFFERENT-FAILURE", "the worker control must run and fail once at insert and its parent"
            definition, normalized = None, []
            for test, source, detail in actual:
                ids = re.findall(r"(?:^definition |under definition )([0-9a-f]{64})(?= )", detail)
                if test != case + "/insert" or len(ids) != 1 or definition is not None and ids[0] != definition:
                    return "DIFFERENT-FAILURE", "unexpected worker assertion scope or count definition"
                definition = ids[0]
                normalized.append((source, detail.replace(definition, "<definition>")))
            actor = "Origin:<nil> Owner:<nil> Service:<nil> Project:<nil> Act:<nil> Proven:false Credential:<nil> Viewer:<nil>"
            parts = "definition <definition> stores ACME-4's parts map[:0], want map[:1]"
            suffixes = (
                " from the oracle's public, author, whole-credential and scoped-author bindings",
                " (Q(NULL) = 1, and Q less Q(NULL) for each author alone and each credential alone)",
            )
            wanted = []
            for kind, identity in (("user", "alice"), ("user", "bob"), ("user", "carol"), ("", "")):
                wanted.append(("backlink_worker_test.go", "the stored read of ACME-4 for {Kind:" + kind + " ID:" + identity + " " + actor + "} under definition <definition> answers the stored count 0, want the stored count Q(a) = 1"))
            if not any(sorted(normalized) == sorted(wanted + [("backlink_worker_test.go", parts + suffix)]) for suffix in suffixes):
                return "DIFFERENT-FAILURE", "worker assertions differ from the one missing public contribution"
        else:
            case = "TestEveryStoredReadAnswersQOfItsReader"
            parts_case = "TestTheStoredReadAddsTheReadersPart"
            stages = ("sql-reader-person-scope", "v1-no-form", "v1-stored-or-live", "v1-stored", "v2-count", "first-frame", "one-read-of-the-count")
            parts_stages = ("author", "other-reader", "no-credential", "proved-session", "authors-own-constraint")
            nodes = [case] + [case + "/" + stage for stage in stages]
            nodes += [parts_case] + [parts_case + "/" + stage for stage in parts_stages]
            public_only = e["control"] == "step1-ckept-2"
            passed = {case + "/one-read-of-the-count"}
            if public_only:
                passed |= {parts_case + "/other-reader", parts_case + "/no-credential"}
            if runs != sorted(nodes) or terminals != sorted(("PASS" if test in passed else "FAIL", test) for test in nodes):
                return "DIFFERENT-FAILURE", "shared membership faults require each selected node to run and reach its exact terminal status once"
            outside = [entry for entry in actual if entry[0] not in nodes]
            if outside:
                return "DIFFERENT-FAILURE", f"source diagnostics outside the selected count cases: {outside}"
            counts = {
                "BRK-1": {"a": 4, "bob": 2, "c": 4, "c-prime": 3, "restricted": 2, "service": 3, "person-scoped": 4, "without-person-scope": 3},
                "BRK-2": {"a": 3, "bob": 2, "c": 3, "c-prime": 3, "restricted": 2, "service": 3, "person-scoped": 3, "without-person-scope": 3},
            }
            wanted = [(case + "/one-read-of-the-count", "backlink_read_parts_test.go", "the statements that carried the stored read, and the reads that sent each:")]
            routes = (
                ("sql-reader-person-scope", "the SQL stored reader", ("person-scoped", "without-person-scope")),
                ("v1-no-form", "GET /api/v1/issues/{issue}", tuple(counts["BRK-1"])),
                ("v1-stored-or-live", "GET /api/v1/issues/{issue}?referenced_by_count=stored_or_live", tuple(counts["BRK-1"])),
                ("v1-stored", "GET /api/v1/issues/{issue}?referenced_by_count=stored", tuple(counts["BRK-1"])),
                ("v2-count", "GET /api/v2/issues/{issue}?include=referenced_by_count", tuple(counts["BRK-1"])),
                ("first-frame", "the first frame of {issue}", ("a", "bob", "c", "c-prime", "person-scoped", "without-person-scope")),
            )
            for stage, what, readers in routes:
                for issue in counts:
                    got = 2 if public_only else {"BRK-1": 6, "BRK-2": 4}[issue]
                    for reader in readers:
                        want = counts[issue][reader]
                        if got != want:
                            wanted.append((case + "/" + stage, "backlink_read_parts_test.go", f"{what.format(issue=issue)} as {reader} answers {got}, want its Q, {want} (Q(NULL) = 2): off by {got - want:+d}"))
            parts_rows = (
                ("author", "BRK-1", 2, "alice", 3, 4),
                ("other-reader", "BRK-1", 2, "bob", 2, 4),
                ("no-credential", "BRK-1", 2, "nobody", 2, 4),
                ("proved-session", "BRK-1", 2, "session", 3, 4),
                ("proved-session", "BRK-1", 2, "bob", 2, 4),
                ("authors-own-constraint", "BRK-3", 1, "alice", 2, 2),
                ("authors-own-constraint", "BRK-3", 1, "bob", 1, 2),
                ("authors-own-constraint", "BRK-3", 1, "nobody", 1, 2),
                ("authors-own-constraint", "BRK-3", 1, "session", 1, 2),
            )
            for stage, issue, public, reader, want, all_got in parts_rows:
                got = public if public_only else all_got
                if got != want:
                    for form in ("", "stored", "stored_or_live"):
                        wanted.append((parts_case + "/" + stage, "backlink_read_parts_test.go", f'{reader}\'s read of {issue} in the form "{form}" answers {got}, want {want}, its own live count: Q(NULL) = {public} plus its part'))
            if sorted(actual) != sorted(wanted):
                return "DIFFERENT-FAILURE", "count assertions differ from the exact shared membership fault, or a structural assertion failed"
            coverage = {
                "the issue's row, to a reader who may see every row": [],
                "the issue's row with progress, to a reader who may see every row": [],
                "the issue's row, to a reader who may not": [],
                "the issue's row with progress, to a reader who may not": [],
                "the stored read alone": [],
            }
            for stage, _, readers in routes:
                for issue in counts:
                    for reader in readers:
                        if stage in ("sql-reader-person-scope", "first-frame"):
                            name = "the stored read alone"
                        else:
                            name = "the issue's row" + (" with progress" if stage.startswith("v1-") else "")
                            name += ", to a reader who may not" if reader == "restricted" else ", to a reader who may see every row"
                        route = "sql-reader" if stage == "sql-reader-person-scope" else stage
                        coverage[name].append(route + " as " + reader)
            held_coverage, active = [], None
            for line in text.splitlines():
                frame = re.match(r"^(?:=== (?:RUN|CONT|NAME)\s+|\s*--- (?:FAIL|PASS|SKIP): )(\S+)", line)
                if frame:
                    active = frame[1]
                if not line.startswith("        the "):
                    continue
                match = re.fullmatch(r"        (the issue's row(?: with progress)?, to a reader who may (?:not|see every row)|the stored read alone): (.*)", line)
                if not match or active != case + "/one-read-of-the-count":
                    return "DIFFERENT-FAILURE", "canonical statement coverage occurs outside its node or names another statement"
                held_coverage.append((match[1], tuple(sorted(match[2].split(", ")))))
            if sorted(held_coverage) != sorted((name, tuple(sorted(readers))) for name, readers in coverage.items()):
                return "DIFFERENT-FAILURE", "the five canonical statement rows lack exact reader and route coverage"
            runtime = re.search(r"panic:|fatal error:|SQLSTATE\b|(?:^|\s)ERROR:|test timed out|signal: (?:aborted|segmentation fault)", text)
            if runtime:
                return "DIFFERENT-FAILURE", runtime.group(0)
        runtime = re.search(r"panic:|fatal error:", text)
        if runtime:
            return "DIFFERENT-FAILURE", runtime.group(0)
    return "MATCH", f"{' '.join(sorted(set(failing)))} at {e['line']}"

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
    arts = os.path.join(run, "keep", job, "gcs", "artifacts.tar.gz")
    if not os.path.exists(arts):
        return "NO-READING", f"no gate artifacts in {arts}"
    with tempfile.TemporaryDirectory() as tmp:
        tree = os.path.join(tmp, "tree")
        os.mkdir(tree)
        with tarfile.open(arts) as archive:
            native = [member for member in archive.getmembers() if member.name == "gate/rules.jsonl"]
            if native:
                needed = ("commit.txt", "rules.jsonl", "partition.log", "bep.json", "test.log")
                members = {member.name: member for member in archive.getmembers()}
                for filename in needed:
                    name = "gate/" + filename
                    if name not in members or not members[name].isfile():
                        return "NO-READING", f"missing {name} in {arts}"
                    archive.extract(members[name], tmp, filter="data")
                with open(os.path.join(tmp, "gate/commit.txt")) as identity:
                    if identity.read().strip() != commit:
                        return "NO-VERDICT", "the gate artifacts identify a different control commit"
                paths = ["bazel/bazel_patterns.py", "bazel/go/go_name_lists.py", "bazel/go/go_build_tags.py"]
                packed = subprocess.run(["git", f"--git-dir={repo}", "archive", commit, *paths], capture_output=True)
                if packed.returncode:
                    return "NO-VERDICT", packed.stderr.decode(errors="replace").strip()
                unpacked = subprocess.run(["tar", "-x", "-C", tree], input=packed.stdout, capture_output=True)
                if unpacked.returncode:
                    return "NO-VERDICT", unpacked.stderr.decode(errors="replace").strip()
                command = [sys.executable, gate_record, tree, "--rules", os.path.join(tmp, "gate/rules.jsonl"),
                           "--partition-log", os.path.join(tmp, "gate/partition.log"),
                           "--bep", os.path.join(tmp, "gate/bep.json"), "--log", os.path.join(tmp, "gate/test.log")]
                judged = subprocess.run(command, capture_output=True, text=True)
            else:
                present = subprocess.run(["git", f"--git-dir={repo}", "cat-file", "-e", f"{commit}:.github/scripts/ci-targets/targets.py"], capture_output=True)
                if present.returncode:
                    return "NO-READING", "no native gate record for a tree without the historical CI selector"
                packed = subprocess.run(["git", f"--git-dir={repo}", "archive", commit, ".github/scripts/ci-targets", "packages/envoy/internal/dispatch/api"], capture_output=True, check=True)
                subprocess.run(["tar", "-x", "-C", tree], input=packed.stdout, check=True)
                legacy = os.path.join(os.environ["FROZEN"], "inputs/step1-m9/gate-record.py")
                first = subprocess.run([sys.executable, legacy, tree], capture_output=True, text=True)
                target = re.search(r"^GATE-RECORD target //packages/envoy/internal/dispatch/api:(\S+)", first.stdout, re.M)
                if not target:
                    return "NO-VERDICT", first.stderr.strip()
                logs = [member for member in archive.getmembers() if member.name.endswith(f"/testlogs/packages/envoy/internal/dispatch/api/{target[1]}/test.log")]
                if len(logs) != 1:
                    return "NO-READING", f"expected one historical test.log in {arts}"
                archive.extract(logs[0], tmp, filter="data")
                judged = subprocess.run([sys.executable, legacy, tree, os.path.join(tmp, logs[0].name)], capture_output=True, text=True)
        if judged.returncode not in (0, 1):
            return "NO-VERDICT", judged.stderr.strip()
        record = judged.stdout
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
