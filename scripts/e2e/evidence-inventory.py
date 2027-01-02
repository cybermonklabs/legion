"""Match every case of a test inventory to a passing, uncached, single-attempt event at one revision."""

import argparse
from collections import defaultdict
import hashlib
import json
from pathlib import Path
import re
import sys
import tarfile
from typing import NamedTuple
import xml.etree.ElementTree as ET

HEADER = ["case", "kind", "target", "test", "subtests", "original"]
KINDS = {"original", "supplement"}
REVISION = re.compile(r"[0-9a-f]{40}")
LABEL = re.compile(r"//[A-Za-z0-9_/.+-]*:[A-Za-z0-9_.+-]+")
NO_CACHE = {"--nocache_test_results", "--cache_test_results=0", "--cache_test_results=no",
            "--cache_test_results=false"}
ARTIFACTS = "artifacts.tar.gz"
RECORD = "run-record.json"


class Row(NamedTuple):
    case: str
    kind: str
    target: str
    test: str
    subtest: str
    original: str

    def path(self):
        return f"{self.test}/{self.subtest}" if self.subtest else self.test


class Run(NamedTuple):
    identifier: str
    directory: Path
    archive: Path


class Target(NamedTuple):
    state: str | None
    cases: dict[str, list[str]]


def read_inventory(path):
    lines = path.read_text(encoding="utf-8").splitlines()
    if not lines or lines[0].split("\t") != HEADER:
        raise ValueError(f"{path}: the header must be {' '.join(HEADER)}")
    rows, seen = [], set()
    for number, line in enumerate(lines[1:], 2):
        fields = line.split("\t")
        if len(fields) != len(HEADER):
            raise ValueError(f"{path}:{number}: expected {len(HEADER)} tab-separated fields")
        case, kind, target, test, subtest, original = fields
        if not case or case in seen:
            raise ValueError(f"{path}:{number}: case {case!r} is empty or repeated")
        if kind not in KINDS:
            raise ValueError(f"{path}:{number}: kind {kind!r} is not original or supplement")
        if not LABEL.fullmatch(target):
            raise ValueError(f"{path}:{number}: target {target!r} is not a //package:name label")
        if not re.fullmatch(r"Test\w*", test):
            raise ValueError(f"{path}:{number}: test {test!r} is not a Go test name")
        if subtest != "-" and not re.fullmatch(r"[^\s/][^\s]*", subtest):
            raise ValueError(f"{path}:{number}: subtests {subtest!r} is not one Go subtest path")
        if (kind == "supplement") != (original == "-"):
            raise ValueError(f"{path}:{number}: an original names its original path, and a supplement gives -")
        seen.add(case)
        rows.append(Row(case, kind, target, test, "" if subtest == "-" else subtest, original))
    if not rows:
        raise ValueError(f"{path}: the inventory names no case")
    return rows


def read_record(directory):
    record = json.loads((directory / RECORD).read_text(encoding="utf-8"))
    test_run = record.get("test_run") if isinstance(record, dict) else None
    if not isinstance(test_run, dict):
        raise ValueError(f"{directory / RECORD}: no test_run object")
    return test_run


def run_identifier(directory, test_run):
    evidence = test_run.get("evidence") or {}
    match = re.search(r"/([^/]+)/artifacts\.tar\.gz$", str(evidence.get("object", "")))
    return match.group(1) if match else directory.name


def label_of(label):
    return label.removeprefix("@@").removeprefix("@")


def bep_events(archive):
    with tarfile.open(archive, "r:gz") as tar:
        for member in tar.getmembers():
            if member.isfile() and member.name.removeprefix("./") == "ordinary/bep.json":
                stream = tar.extractfile(member)
                return [json.loads(line) for line in stream.read().decode("utf-8").splitlines() if line.strip()]
    raise ValueError(f"{archive}: no ordinary/bep.json")


def identity_refusals(directory, revision):
    test_run = read_record(directory)
    identifier = run_identifier(directory, test_run)
    commit = test_run.get("commit")
    if commit != revision:
        return identifier, [f"run {identifier}: test_run.commit {commit} is not the named revision {revision}"]
    refusals = []
    flags = test_run.get("flags") or []
    if not NO_CACHE & set(flags):
        refusals.append(f"run {identifier}: test_run.flags has no --nocache_test_results, so Bazel could reuse results")
    archive = directory / ARTIFACTS
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    recorded = (test_run.get("evidence") or {}).get("sha256")
    if digest != recorded:
        refusals.append(f"run {identifier}: {ARTIFACTS} has SHA-256 {digest}, and the record names {recorded}")
        return identifier, refusals
    metadata, options = None, set()
    for event in bep_events(archive):
        if "buildMetadata" in event:
            metadata = (event["buildMetadata"].get("metadata") or {}).get("COMMIT_SHA")
        if "optionsParsed" in event:
            parsed = event["optionsParsed"]
            options |= set(parsed.get("cmdLine") or []) | set(parsed.get("explicitCmdLine") or [])
    if metadata != revision:
        refusals.append(f"run {identifier}: the build event file names COMMIT_SHA {metadata}, not {revision}")
    if not NO_CACHE & options:
        refusals.append(f"run {identifier}: the build event file shows no --nocache_test_results")
    return identifier, refusals


def case_status(testcase):
    children = {child.tag for child in testcase}
    if children & {"failure", "error"}:
        return "FAIL"
    if "skipped" in children:
        return "SKIPPED"
    return "PASS"


def target_results(archive):
    events = bep_events(archive)
    attempts, summaries, reports = defaultdict(list), {}, defaultdict(list)
    for event in events:
        key = event.get("id") or {}
        if "testResult" in key:
            label = label_of(key["testResult"]["label"])
            result = event.get("testResult") or {}
            attempts[label].append((key["testResult"], result))
            for output in result.get("testActionOutput") or []:
                if output.get("name") == "test.xml":
                    _, found, rest = str(output.get("uri", "")).partition("/testlogs/")
                    if found:
                        reports[label].append("ordinary/testlogs/" + rest)
        elif "testSummary" in key:
            summaries[label_of(key["testSummary"]["label"])] = event.get("testSummary") or {}
    with tarfile.open(archive, "r:gz") as tar:
        members = {member.name.removeprefix("./"): member for member in tar.getmembers() if member.isfile()}
        targets = {}
        for label, results in attempts.items():
            state = None
            per_shard = defaultdict(list)
            for identity, result in results:
                per_shard[identity.get("shard", 0)].append(identity)
                if result.get("cachedLocally") or (result.get("executionInfo") or {}).get("cachedRemotely"):
                    state = "CACHED"
            retried = any(len(group) > 1 or any(item.get("attempt", 1) != 1 or item.get("run", 1) != 1 for item in group)
                          for group in per_shard.values())
            summary = summaries.get(label, {})
            if state is None and (retried or summary.get("overallStatus") == "FLAKY"
                                  or int(summary.get("attemptCount", 1)) > len(per_shard)):
                state = "RETRIED"
            cases = defaultdict(list)
            for name in reports[label]:
                member = members.get(name)
                if member is None:
                    continue
                root = ET.fromstring(tar.extractfile(member).read())
                for testcase in root.iter("testcase"):
                    cases[testcase.get("name", "")].append(case_status(testcase))
            targets[label] = Target(state, dict(cases))
    return targets


def row_status(row, target):
    if target.state:
        return target.state
    found = target.cases.get(row.path(), [])
    if len(found) > 1:
        return "RETRIED"
    return found[0] if found else "MISSING"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--inventory", type=Path, required=True, help="TSV of the required cases")
    parser.add_argument("--revision", required=True, help="the full commit every run must have tested")
    parser.add_argument("--run", type=Path, action="append", required=True, metavar="DIR",
                        help=f"directory with a run's {RECORD} and {ARTIFACTS} (repeatable)")
    args = parser.parse_args()
    try:
        if not REVISION.fullmatch(args.revision):
            raise ValueError(f"--revision {args.revision!r} is not a full commit of 40 lower-case hex characters")
        rows = read_inventory(args.inventory)
        runs, refusals = [], []
        for directory in args.run:
            identifier, refused = identity_refusals(directory, args.revision)
            runs.append(Run(identifier, directory, directory / ARTIFACTS))
            refusals.extend(refused)
        if refusals:
            for refusal in refusals:
                print(refusal, file=sys.stderr)
            print(f"{parser.prog}: no test result of any run was read", file=sys.stderr)
            return 1
        found = defaultdict(list)
        for run in runs:
            for label, target in target_results(run.archive).items():
                found[label].append((run.identifier, target))
    except (OSError, KeyError, TypeError, ValueError, tarfile.TarError, ET.ParseError) as exc:
        print(f"{parser.prog}: {exc}", file=sys.stderr)
        return 2
    print("\t".join(["case", "target", "path", "status", "run"]))
    passed = 0
    for row in rows:
        held = found.get(row.target, [])
        if not held:
            status, identifier = "MISSING", "-"
        elif len(held) > 1:
            status, identifier = "RETRIED", ",".join(identifier for identifier, _ in held)
        else:
            identifier, target = held[0]
            status = row_status(row, target)
        passed += status == "PASS"
        print("\t".join([row.case, row.target, row.path(), status, identifier]))
    print(f"{passed} of {len(rows)} inventory cases PASS at {args.revision} in "
          f"{', '.join(run.identifier for run in runs)}", file=sys.stderr)
    return int(passed != len(rows))


if __name__ == "__main__":
    sys.exit(main())
