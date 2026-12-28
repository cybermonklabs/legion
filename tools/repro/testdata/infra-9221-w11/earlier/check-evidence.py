from base64 import b64decode
from collections import Counter
from contextlib import contextmanager
import gzip
import json
from pathlib import Path
import re
import subprocess
import sys
import tarfile

from jsonschema import Draft202012Validator, RefResolver


ROOT = Path(sys.argv[1])
ROLL = "separate-optional-roll-8e23c9d8"
DISPLAY = "disposable-display-guard-96733ab8"
OLD_DISPLAY = "old-source-changes-96733ab8"
MEMBER = "w11-evidence/"
MARKER = "requirements_as_nodes"
LEGACY = "e86b13f687dafdbdea0c3fb8c6bfc047d79ce893"
DAEMON = "8e23c9d8d6c78dae35019bd35a20549b86124175"
OLD_WRITER = "558f8c499ea85984006718e2257d0910edd451c4"
FIXTURE = "96733ab8ce30ede45fb9b10a52119b53e8f1a304"


@contextmanager
def load(label):
    with tarfile.open(ROOT / (label + ".tar.gz")) as archive:
        def read(name):
            return archive.extractfile(MEMBER + name).read()
        yield read


def git(*args):
    return subprocess.check_output(["git", f"--git-dir={ROOT / 'objects.git'}", *args])


def controlled(check, bad, label):
    try:
        check(bad)
    except AssertionError:
        print(f"CONTROL REJECTED {label}")
    else:
        raise RuntimeError(f"control survived: {label}")


def exact_stages(read, edges):
    for before, after in edges:
        assert read(after + ".patch") == git("diff", "--binary", "--unified=0", before, after)

def issue_validator(read, stage, version):
    schema = json.loads(read(f"{stage}-v{version}-schema.json"))
    candidates = [p for p in schema["paths"] if p.endswith("/issues/{key}")]
    assert len(candidates) == 1
    response = schema["paths"][candidates[0]]["get"]["responses"]["200"]
    fragment = next(iter(response["content"].values()))["schema"]
    return Draft202012Validator(fragment, resolver=RefResolver.from_schema(schema))


def check_wire(read):
    for version in (1, 2):
        bodies = {case: json.loads(read(f"{stem}-v{version}.json")) for case, stem in (
            ("absent", "old"), ("unmarked", "unmarked"), ("marked", "marked"))}
        assert MARKER not in bodies["absent"] and MARKER not in bodies["unmarked"]
        assert bodies["marked"][MARKER] is True
        for body in bodies.values():
            assert body["primary_artifact_id"] and body["verification_artifact_id"]
            assert body["primary_artifact_id"] != body["verification_artifact_id"]
        for label, key, value in (("explicit_false", MARKER, False), ("invalid", MARKER, "false"),
                                  ("unrelated", "unrelated_w11_input", True)):
            bodies[label] = dict(bodies["unmarked"], **{key: value})
        for stage in ("old", "new"):
            validator = issue_validator(read, stage, version)
            verdicts = {name: validator.is_valid(body) for name, body in bodies.items()}
            assert len(verdicts) == 6 and verdicts == json.loads(read(f"{stage}-v{version}-verdict.json"))
            print(f"V{version} {stage} schema {verdicts}")


def check_history(approved, changed, removed, live_changed, live_removed):
    assert approved == changed == removed
    assert json.loads(approved)["revision"] == 2
    assert (json.loads(live_changed)["revision"], json.loads(live_removed)["revision"]) == (3, 4)
    assert live_changed != approved and live_removed != approved


def check_sessions(read, guarded):
    output = read("source-control.log").decode()
    cases = re.findall(r"kind=(\w+) pid=(\d+) oldHTTP=(\d+) old=(\d+) live=(\d+) saved=(\d+) sameDigest=true", output)
    cases = {operation: (int(pid), int(status), tuple(map(int, (old, live, saved))))
             for operation, pid, status, old, live, saved in cases}
    assert cases.keys() == {"edit", "remove", "retract"}
    for operation, (pid, status, revisions) in sorted(cases.items()):
        old = read(f"previous-{operation}.log").decode()
        assert f"old HTTP {operation} status={status} prior_connection={pid} later_connection={pid}" in old
        assert f"commit_hook_pid={pid}" in old and "--- PASS: TestW11OldSourceWriter " in old
        count = revisions[0]
        after = count + int(guarded)
        assert revisions == (count, after, after)
        print(f"{'GUARD' if guarded else 'ORIGINAL'} {operation} HTTP {status} backend {pid} revisions {revisions}")
    gone = re.findall(r"gone old=(\d+) live=(\d+) saved=(\d+)", output)
    assert gone == ([("1", "2", "2")] if guarded else [("1", "1", "1")])
    print(f"{'GUARD' if guarded else 'ORIGINAL'} ancestor removal {gone[0]}")
    if guarded:
        locks = re.findall(r"busy (\w+) refused with 55P03", output)
        assert locks == sorted(set(locks)) and len(locks) == 10
        starts = Counter(re.findall(r"^=== RUN\s+(Test\w+)\s*$", output, re.M))
        passes = Counter(re.findall(r"^--- PASS: (Test\w+) ", output, re.M))
        assert len(starts) == 17 and starts == passes and "--- SKIP:" not in output
        assert "--- PASS: TestDisplayChangeDoesNotLicenseNativeAppend " in output
        print("GUARD 17 top-level passes, 10 distinct busy-table refusals")
    else:
        assert output.count("stale saved answer after old") == 4


with load(ROLL) as roll:
    validator = issue_validator(roll, "old", 2)
    unmarked = json.loads(roll("unmarked-v2.json"))
    def accepts(body):
        assert validator.is_valid(body)

    controlled(accepts, dict(unmarked, **{MARKER: False}), "explicit false against the old V2 schema")
    history = tuple(roll(name + ".json") for name in (
        "approved-approved", "changed-approved", "removed-approved", "changed-current", "removed-current"))
    controlled(lambda attempted: check_history(*attempted), (history[0], history[3], *history[2:]),
               "substituted current payload at historical revision")
    check_history(*history)
    exact_stages(roll, [(LEGACY, DAEMON)])
    check_wire(roll)
    for label in ("reader-old", "reader-new"):
        text = roll(label + ".log").decode()
        assert len(re.findall(r"^\s+--- PASS: TestW11RollIssueRead/", text, re.M)) == 5
        assert "--- SKIP:" not in text
    calls = re.findall(r"DAEMON_REQUEST path=(\S+) status=(\d+) contract=(\d+)", roll("caller.log").decode())
    assert len(calls) == 18 and all(status == "200" and version == "427" for _, status, version in calls)
    assert sum(path.endswith("requirements?revision=2") for path, _, _ in calls) == 2
    print("ROLL 10 daemon reader cases, 18 gate and close requests, 2 historical revision 2 reads")

with load(OLD_DISPLAY) as old, load(DISPLAY) as candidate:
    controlled(lambda read: check_sessions(read, True), old, "unprotected writer leaves a stale revision")
    exact_stages(candidate, [(LEGACY, OLD_WRITER), (OLD_WRITER, FIXTURE)])
    for name in ("current_test.go", "previous_test.go", "source.txt", OLD_WRITER + ".patch", FIXTURE + ".patch"):
        assert old(name) == candidate(name)
    check_sessions(old, False)
    check_sessions(candidate, True)

for label in (ROLL, DISPLAY):
    driver = (ROOT / ".w11-review-7uei88m3" / (label + ".input")).read_bytes()
    with load(label) as read:
        encoded = re.findall(rb'(?m)^printf %s ([A-Za-z0-9+/=]+) \| base64 -d \| gzip -d > "\$out/proof\.sh"$', driver)
        assert len(encoded) == 1 and gzip.decompress(b64decode(encoded[0], validate=True)) == read("proof.sh")
    receipt = json.loads((ROOT / (label + "-run-record.json")).read_text())
    assert receipt["held_state"]["test_container_state"] == {"kind": "terminated", "exitCode": 0}
    print(f"RECEIPT {label} matches submitted driver bytes and container exit 0")
