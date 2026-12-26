from collections import Counter
import json
from pathlib import Path
import re
import sys

if len(sys.argv) != 3 or sys.argv[1] not in ("omit-credential", "omit-scoped", "recorded-frame"):
    sys.exit("usage: judge-control.py <omit-credential|omit-scoped|recorded-frame> <artifacts>")
control, directory = sys.argv[1:]
root = Path(directory)
parent = "TestEveryStoredReadAnswersQOfItsReader"
ref_parent = "TestGoingRunsBacklinkCountDistinguishesPersonScope"
errors = []
diagnostic = re.compile(r"^\s*([\w.-]+\.go):\d+: ([^\n]+)", re.M)
clone_notice = re.compile(r"storetest: dispatch_test_run_[a-f0-9_]+ cloned from dispatch_shared_v[0-9]+_[a-f0-9_]+ in [0-9.]+(?:ns|µs|ms|s)$")


def diagnostics(output):
    return [(file, message) for file, message in diagnostic.findall(output.replace("\x16", "")) if not clone_notice.fullmatch(message)]


def require(condition, message):
    if not condition:
        errors.append(message)


def read(name, tests, failed, status):
    events = []
    try:
        lines = (root / f"{name}.jsonl").read_text().splitlines()
        actual_status = (root / f"{name}.status").read_text().strip()
    except OSError as error:
        require(False, f"{name}: cannot read control output: {error}")
        return events
    for number, line in enumerate(lines, 1):
        try:
            event = json.loads(line)
        except ValueError:
            require(not line.strip() or line.startswith("go: downloading "), f"{name}:{number}: non-JSON output")
            continue
        if not isinstance(event, dict) or "Action" not in event:
            require(False, f"{name}:{number}: not a Go JSON event")
            continue
        if event["Action"] in ("build-output", "build-fail"):
            require(event["Action"] != "build-fail", f"{name}: build failure")
            events.append(event)
            continue
        require(event.get("Package") == f"github.com/sjawhar/envoy/internal/dispatch/{name}", f"{name}:{number}: unexpected package {event.get('Package')}")
        events.append(event)
    require(bool(events), f"{name}: no Go JSON events")
    require(actual_status == str(status), f"{name}: go test exited {actual_status}, want {status}")
    require(not any(event["Action"] == "skip" for event in events), f"{name}: a test skipped")
    runs = Counter(event["Test"] for event in events if event["Action"] == "run" and "Test" in event)
    require(runs == Counter({test: 1 for test in tests}), f"{name}: test run counts {dict(runs)}, want each expected test once")
    terminals = Counter((event["Test"], event["Action"]) for event in events if event["Action"] in ("pass", "fail", "skip") and "Test" in event)
    expected_terminals = Counter({(test, "fail" if test in failed else "pass"): 1 for test in tests})
    require(terminals == expected_terminals, f"{name}: test result counts {dict(terminals)}, want {dict(expected_terminals)}")
    package_results = Counter(event["Action"] for event in events if event["Action"] in ("pass", "fail", "skip") and "Test" not in event)
    require(package_results == Counter({"fail" if status else "pass": 1}), f"{name}: package result counts {dict(package_results)}")
    outputs = "".join(event.get("Output", "") for event in events)
    require(not re.search(r"\[build failed\]|\[setup failed\]|panic:|fatal error:|: undefined: |: syntax error", outputs), f"{name}: build, setup or runtime failure")
    return events


expected = {
    parent + "/first-frame": [
        "the first frame of BRK-1 as a answers 3, want its Q, 4 (Q(NULL) = 2): off by -1",
        "the first frame of BRK-1 as person-scoped answers 3, want its Q, 4 (Q(NULL) = 2): off by -1",
    ],
}
if control == "omit-scoped":
    expected[parent + "/sql-reader-person-scope"] = [
        "the SQL stored reader as person-scoped answers 3, want its Q, 4 (Q(NULL) = 2): off by -1",
    ]
    for name, path in (
        ("v1-no-form", "/api/v1/issues/BRK-1"),
        ("v1-stored-or-live", "/api/v1/issues/BRK-1?referenced_by_count=stored_or_live"),
        ("v1-stored", "/api/v1/issues/BRK-1?referenced_by_count=stored"),
        ("v2-count", "/api/v2/issues/BRK-1?include=referenced_by_count"),
    ):
        expected[parent + "/" + name] = [
            f"GET {path} as {reader} answers 3, want its Q, 4 (Q(NULL) = 2): off by -1"
            for reader in ("a", "person-scoped")
        ]
api_failed = set(expected) | {parent}
api_tests = api_failed | ({parent + "/one-read-of-the-count"} if control == "omit-scoped" else set())
if control == "omit-credential":
    expected = {
        parent + "/" + name: [message]
        for name, message in (
            ("first-frame", "the first frame of BRK-1 as c answers 3, want its Q, 4 (Q(NULL) = 2): off by -1"),
            ("v1-no-form", "GET /api/v1/issues/BRK-1 as c answers 3, want its Q, 4 (Q(NULL) = 2): off by -1"),
            ("v1-stored-or-live", "GET /api/v1/issues/BRK-1?referenced_by_count=stored_or_live as c answers 3, want its Q, 4 (Q(NULL) = 2): off by -1"),
            ("v1-stored", "GET /api/v1/issues/BRK-1?referenced_by_count=stored as c answers 3, want its Q, 4 (Q(NULL) = 2): off by -1"),
            ("v2-count", "GET /api/v2/issues/BRK-1?include=referenced_by_count as c answers 3, want its Q, 4 (Q(NULL) = 2): off by -1"),
        )
    }
    api_failed = set(expected) | {parent}
    api_tests = api_failed | {parent + "/sql-reader-person-scope", parent + "/one-read-of-the-count"}
api = read("api", api_tests, api_failed, 1)
for test in api_tests:
    output = "".join(event.get("Output", "") for event in api if event.get("Test") == test)
    actual = diagnostics(output)
    if test == parent + "/one-read-of-the-count":
        actual = [entry for entry in actual if entry != ("backlink_read_parts_test.go", "the statements that carried the stored read, and the reads that sent each:")]
    wanted = [("backlink_read_parts_test.go", message) for message in expected.get(test, [])]
    require(Counter(actual) == Counter(wanted), f"{test}: diagnostics {actual}, want {wanted}")
    for message in expected.get(test, []):
        print(f"SCOPED-CONTROL-EXPECTED {test}: {message}")
require(not any(diagnostics(event.get("Output", "")) for event in api if event.get("Test") not in api_tests), "api: diagnostic outside an expected test")

stages = ("going-runs", "whole-credential", "going-runs-again")
readers = ("scoped", "unscoped", "another-author", "no-credential")
ref_tests = {ref_parent}
ref_expected = {}
for stage in stages:
    stage_test = ref_parent + "/" + stage
    ref_tests.add(stage_test)
    ref_tests.update(stage_test + "/" + reader for reader in readers)
    affected = (
        ("scoped", "unscoped") if control == "omit-credential" and stage == "whole-credential"
        else ("scoped",) if control == "omit-scoped" and stage != "whole-credential"
        else ()
    )
    for reader in affected:
        ref_expected[stage_test + "/" + reader] = ["stored count = {Count:0 Stored:true} (<nil>), want 1 stored"]
    if affected:
        ref_expected[stage_test] = ["oracle:scoped-alice"] + (["oracle:unscoped-alice"] if control == "omit-credential" else [])
ref_failed = set(ref_expected) | ({ref_parent} if ref_expected else set())
refs = read("refs", ref_tests, ref_failed, 1 if ref_failed else 0)

oracle = re.compile(
    r"the stored read of ACME-4 for \{Kind:user ID:alice Origin:<nil> Owner:<nil> "
    r"Service:<nil> Project:<nil> Act:<nil> Proven:false Credential:(<nil>|0x[1-9a-f][0-9a-f]{0,15}) "
    r"Viewer:<nil>\} under definition ([0-9a-f]{64}) answers the stored count 0, want the stored count Q\(a\) = 1"
)
identities = {}
for test in sorted(ref_tests):
    output = "".join(event.get("Output", "") for event in refs if event.get("Test") == test)
    actual = []
    for file, message in diagnostics(output):
        match = oracle.fullmatch(message) if file == "backlink_parts_test.go" else None
        if match:
            credential, definition = match.groups()
            require(identities.setdefault("definition", definition) == definition, f"{test}: inconsistent definition")
            if credential != "<nil>":
                require(identities.setdefault("scoped credential pointer", credential) == credential, f"{test}: inconsistent scoped credential pointer")
            message = "oracle:unscoped-alice" if credential == "<nil>" else "oracle:scoped-alice"
        actual.append((file, message))
    wanted = [("backlink_parts_test.go", message) for message in ref_expected.get(test, [])]
    require(Counter(actual) == Counter(wanted), f"{test}: diagnostics {actual}, want {wanted}")
require(not any(diagnostics(event.get("Output", "")) for event in refs if event.get("Test") not in ref_tests), "refs: diagnostic outside an expected test")
for error in errors:
    print("SCOPED-CONTROL-FAIL " + error)
print(f"SCOPED-CONTROL-VERDICT mutation={control} status={'FAIL' if errors else 'MATCH'}")
sys.exit(bool(errors))
