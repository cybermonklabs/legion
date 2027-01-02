import argparse
from collections import defaultdict
import csv
from dataclasses import dataclass
import json
import os
from pathlib import Path
import re
import shlex
import signal
import subprocess
import sys
import tempfile
import time
from urllib.parse import unquote, urlsplit
from xml.etree import ElementTree


HEADER = "check_sha256 runner target test subtests role fault_id patch".split()
CHECK_ID = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9_-]*\Z")
LABEL = re.compile(r"//[a-zA-Z0-9_./+~-]*:[a-zA-Z0-9_./+~-]+\Z")
GO_TEST = re.compile(r"(?:Test|Example|Benchmark|Fuzz)(?:[A-Z0-9_]|$)")
GO_PROGRESS = re.compile(r"^=== (RUN|NAME|CONT|PAUSE)\s+(.*)$")
GO_END = re.compile(r"^\s*--- (PASS|FAIL|SKIP): (.*) \([\d.]+s\)$")
GO_DIAGNOSTIC = re.compile(r"^\s+\S+\.go:[0-9]+:\s+\S")
CRASH = re.compile(r"(?mi)^(?:panic:|fatal error:|runtime error:|SIG(?:SEGV|ABRT|KILL|BUS)\b|Test timed out\b)")
BUN_ASSERTION = re.compile(r"\bAssertionError\b|\bexpect\(|\bExpected (?:number of calls|asymmetric matcher):|\bExpected:.*\bReceived:", re.S)
ABSENCE = {"UNMAPPED", "ABSENT", "SKIPPED", "CONTROL_NOT_APPLIED", "NOT_RUNNABLE_HERE", "CONTROLS_MISSING"}


class Refusal(ValueError):
    def __init__(self, reason, detail):
        self.reason = reason
        super().__init__(detail)


@dataclass(frozen=True)
class Row:
    check_sha256: str
    runner: str
    target: str
    test: str
    subtests: str
    role: str
    fault_id: str
    patch: str

    @property
    def names(self):
        return [self.test] + [f"{self.test}/{item}" for item in split_list(self.subtests)]

    @property
    def go(self):
        return bool(GO_TEST.match(self.test)) and "bun_test" not in self.target

    @property
    def flags(self):
        if not self.go:
            return ()
        names = self.names[1:] or [self.test]
        pattern = "|".join("/".join(f"^{re.escape(part)}$" for part in name.split("/")) for name in names)
        return f"--test_arg=-test.run={pattern}", "--test_arg=-test.v"


def split_list(value):
    return [piece.strip() for piece in value.split(",") if piece.strip()]


def check_name(value):
    if not CHECK_ID.fullmatch(value):
        raise Refusal("UNMAPPED", f"Invalid check id {value!r}")
    return value


def read_map(directory, check):
    path = directory / f"{check_name(check)}.tsv"
    if not path.is_file():
        raise Refusal("UNMAPPED", f"No rows at {path.name}")
    with path.open(newline="", encoding="utf-8") as stream:
        entries = csv.reader(stream, delimiter="\t", strict=True)
        if next(entries, None) != HEADER:
            raise Refusal("UNMAPPED", f"Invalid header in {path.name}")
        rows = [Row(*entry) for entry in entries if entry]
    if not rows:
        raise Refusal("UNMAPPED", f"No rows in {path.name}")
    if len({row.check_sha256 for row in rows}) != 1 or not re.fullmatch(r"[0-9a-f]{64}", rows[0].check_sha256):
        raise Refusal("UNMAPPED", f"Expected one SHA-256 for {check}")
    for row in rows:
        if row.role not in {"treatment", "control_case", "control"} or row.runner not in {"bazel", "none", "script"}:
            raise Refusal("UNMAPPED", f"Unknown role or runner in {path.name}")
        if row.runner == "bazel" and (not LABEL.fullmatch(row.target) or not row.test):
            raise Refusal("UNMAPPED", f"Invalid Bazel target or case in {path.name}")
        if row.role == "control_case" and not split_list(row.subtests):
            raise Refusal("UNMAPPED", f"In-test control has no subtest in {path.name}")
        if row.role == "control" and (not row.fault_id or not row.patch):
            raise Refusal("CONTROL_NOT_APPLIED", f"Control has no fault id or patch in {path.name}")
    return rows


def git(*args, input_text=None, check=True):
    return subprocess.run(["git", *args], input=input_text, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, text=True, check=check)


def assert_clean(head):
    if git("rev-parse", "HEAD").stdout.strip() != head or git("status", "--porcelain", "--untracked-files=all").stdout:
        raise Refusal("CONTROL_NOT_APPLIED", "The checkout is no longer clean at the tested head")


def go_cases(log):
    ran, ends, diagnostics = set(), {}, {}
    current = None
    for line in log.splitlines():
        progress = GO_PROGRESS.match(line)
        end = GO_END.match(line)
        if progress:
            action, name = progress.groups()
            current = None if action == "PAUSE" else name
            if action == "RUN":
                ran.add(name)
        elif end:
            status, name = end.groups()
            if name in ran:
                ends[name] = status.lower()
        elif current and GO_DIAGNOSTIC.match(line):
            diagnostics.setdefault(current, line.strip())
    return {name: (end, diagnostics.get(name)) for name, end in ends.items()}


def xml_cases(xml):
    if not xml:
        return {}
    root = ElementTree.fromstring(xml)
    results = {}
    for case in root.iter("testcase"):
        name = case.get("name", "")
        suite = case.get("classname", "")
        failure = case.find("failure")
        if case.find("error") is not None:
            result = ("fail", None)
        elif failure is not None:
            words = "\n".join([failure.get("message", ""), "".join(failure.itertext())])
            assertion = next((line.strip() for line in words.splitlines() if line.strip()), None) if BUN_ASSERTION.search(words) and not CRASH.search(words) else None
            result = ("fail", assertion)
        elif case.find("skipped") is not None or case.get("status") in {"notrun", "skipped", "disabled"}:
            result = ("skip", None)
        else:
            result = ("pass", None)
        results.setdefault(name, []).append(result)
        if suite:
            for full in {f"{suite} > {name}", f"{suite} {name}"}:
                results.setdefault(full, []).append(result)
    return {name: items[0] for name, items in results.items() if len(items) == 1}


@dataclass
class TestRun:
    code: int
    statuses: list
    cases: dict
    crash: bool
    complete: bool


def read_attempts(events, target, go):
    statuses, cases = [], defaultdict(list)
    crash, complete = False, False
    if not events.is_file():
        return statuses, {}, crash, complete
    with events.open(encoding="utf-8") as stream:
        for line in stream:
            event = json.loads(line)
            event_id = event.get("id", {})
            complete |= "buildFinished" in event_id
            if event_id.get("testResult", {}).get("label") != target:
                continue
            result = event.get("testResult", {})
            statuses.append(result.get("status", ""))
            reports = {}
            for item in result.get("testActionOutput", []):
                uri = urlsplit(item.get("uri", ""))
                if item.get("name") in {"test.log", "test.xml"} and uri.scheme == "file" and not uri.netloc:
                    path = Path(unquote(uri.path))
                    if path.is_file():
                        reports[item["name"]] = path.read_text(encoding="utf-8", errors="replace")
            log = reports.get("test.log", "")
            crash |= bool(CRASH.search(log))
            reported = go_cases(log) if go else xml_cases(reports.get("test.xml"))
            for name, finding in reported.items():
                cases[name].append(finding)
    return statuses, {name: items[0] for name, items in cases.items() if len(items) == 1}, crash, complete


def tool_version(tool):
    try:
        command = ["go", "version"] if tool == "go" else [tool, "--version"]
        return subprocess.check_output(command, stderr=subprocess.DEVNULL, text=True).strip()
    except (OSError, subprocess.CalledProcessError):
        return None


def run_bazel(row, directory, commands):
    events = directory / "events.json"
    events.unlink(missing_ok=True)
    startup = shlex.split(os.environ.get("CHECK_PROOFS_BAZEL_STARTUP", ""))
    flags = shlex.split(os.environ.get("CHECK_PROOFS_BAZEL_FLAGS", ""))
    command = ["bazel", *startup, "test", row.target, "--config=ci", "--flaky_test_attempts=1",
               "--runs_per_test=1", "--remote_download_minimal", "--build_event_json_file_path_conversion=false",
               *flags, f"--build_event_json_file={events}", *row.flags]
    started = time.monotonic()
    run = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
    statuses, cases, crash, complete = read_attempts(events, row.target, row.go)
    commands.append({"argv": command, "exit": run.returncode, "seconds": round(time.monotonic() - started, 3),
                     "statuses": statuses})
    if not statuses or crash:
        print(run.stdout, file=sys.stdout, end="")
    return TestRun(run.returncode, statuses, cases, crash, complete)


def record_cases(report, row, names, observed, phase):
    found = [observed.cases.get(name, ("absent", None)) for name in names]
    report["cases"].extend({"role": row.role, "fault_id": row.fault_id, "target": row.target,
                            "phase": phase, "case": name, "end": end}
                           for name, (end, _) in zip(names, found))
    return found


def expected_cases(row, observed, names, control):
    if control and not observed.statuses and observed.code == 1:
        return "CONTROL_NO_COMPILE"
    if control and (observed.crash or not observed.complete or observed.code not in {0, 3}
                    or any(status not in {"PASSED", "FAILED"} for status in observed.statuses)):
        return "CONTROL_CRASH"
    ends = [observed.cases.get(name, ("absent", None))[0] for name in names]
    if "absent" in ends:
        return "ABSENT"
    if "skip" in ends:
        return "SKIPPED"
    if not control:
        if not observed.complete or observed.code or observed.crash or not observed.statuses or set(ends) != {"pass"}:
            return "TREATMENT_RED"
        return None
    if "pass" in ends or observed.code == 0:
        return "CONTROL_STAYS_GREEN"
    if "FAILED" not in observed.statuses or any(not observed.cases[name][1] for name in names):
        return "CONTROL_CRASH"
    return None


def apply_fault(row, root, head, fault, execute):
    path = (root / row.patch).resolve()
    if not path.is_relative_to(root) or not path.is_file():
        raise Refusal("CONTROL_NOT_APPLIED", f"Patch {row.patch!r} is outside the checkout or missing")
    patch = path.read_text(encoding="utf-8")
    result = git("apply", "--index", "-", input_text=patch, check=False)
    if result.returncode:
        raise Refusal("CONTROL_NOT_APPLIED", f"Patch {row.patch!r} did not apply: {result.stderr.strip()}")
    try:
        if not git("diff", "--cached", "--name-only").stdout:
            raise Refusal("CONTROL_NOT_APPLIED", f"Patch {row.patch!r} made no change")
        fault["applied"] = True
        return execute()
    finally:
        result = git("apply", "--index", "--reverse", "-", input_text=patch, check=False)
        if result.returncode:
            raise Refusal("CONTROL_NOT_APPLIED", f"Could not reverse patch {row.patch!r}: {result.stderr.strip()}")
        assert_clean(head)


def run_rows(rows, report, root, temporary, probe, issues):
    treatments = [row for row in rows if row.role == "treatment"]
    controls = [row for row in rows if row.role != "treatment"]
    if not treatments:
        raise Refusal("UNMAPPED", "The map has no treatment")
    if probe:
        rows = [row for row in treatments if row.runner == "bazel"]
    elif any(row.runner != "bazel" for row in rows):
        raise Refusal("NOT_RUNNABLE_HERE", "This proof needs a runner other than Bazel")
    elif not controls:
        raise Refusal("CONTROLS_MISSING", "The map has no control")

    def execute(row):
        return run_bazel(row, temporary, report["commands"])

    def record(row, names, observation, phase):
        found = record_cases(report, row, names, observation, phase)
        reason = expected_cases(row, observation, names, phase == "fault")
        if reason:
            issues.append((reason, f"{row.target} {' '.join(names)} ({phase})"))
        return next((line for end, line in found if end == "fail" and line), None)

    baseline = {}
    for row in rows:
        if row.role == "control" and any(other.role != "control" and (other.target, other.flags) == (row.target, row.flags) and set(row.names) <= set(other.names) for other in rows):
            continue
        key = (row.target, row.flags)
        if key not in baseline:
            baseline[key] = execute(row)
            assert_clean(report["head"])
        record(row, row.names, baseline[key], "baseline")
    faults = defaultdict(list)
    for row in rows:
        if row.role == "control":
            faults[(row.fault_id, row.patch)].append(row)
    for (fault_id, patch), group in faults.items():
        fault = {"id": fault_id, "patch": patch, "applied": False, "first_failing_line": None}
        report["faults"].append(fault)

        def replay():
            replays = {}
            for row in group:
                key = (row.target, row.flags)
                if key not in replays:
                    replays[key] = execute(row)
                line = record(row, row.names[1:] or row.names, replays[key], "fault")
                fault["first_failing_line"] = fault["first_failing_line"] or line

        try:
            apply_fault(group[0], root, report["head"], fault, replay)
        except Refusal as error:
            issues.append((error.reason, str(error)))
            assert_clean(report["head"])


def save_report(args, report):
    output = args.out.resolve()
    output.mkdir(parents=True, exist_ok=True)
    (output / f"{args.check}.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
    lines = [report["outcome"], "", f"`{args.check}` at `{report['head']}`"]
    if report["reason"]:
        lines.extend(["", f"**{report['reason']}**", "", report["detail"]])
    lines.extend(["", f"{len(report['cases'])} case results across {len(report['commands'])} Bazel calls."])
    for fault in report["faults"]:
        lines.extend(["", f"- `{fault['id']}` {'applied' if fault['applied'] else 'did not apply'}"])
        if fault["first_failing_line"]:
            lines.extend(["", "      " + fault["first_failing_line"]])
    summary = "\n".join(lines) + "\n"
    (output / f"{args.check}.md").write_text(summary, encoding="utf-8")
    if destination := os.environ.get("GITHUB_STEP_SUMMARY"):
        with Path(destination).open("a", encoding="utf-8") as stream:
            stream.write(summary + "\n")


def run(args):
    check_name(args.check)
    started = time.monotonic()
    report = {"check_id": args.check, "sha256": None, "repo": os.environ.get("GITHUB_REPOSITORY"),
              "pull_request": os.environ.get("CHECK_PROOFS_PULL_REQUEST") or None,
              "head": None, "tree": None, "driver_head": os.environ.get("CHECK_PROOFS_DRIVER_HEAD"),
              "run_id": os.environ.get("GITHUB_RUN_ID"), "job": os.environ.get("GITHUB_JOB"),
              "attempt": os.environ.get("GITHUB_RUN_ATTEMPT"), "bazel_version": None, "go_version": None,
              "commands": [], "cases": [], "faults": []}
    issues = []
    try:
        root = Path(git("rev-parse", "--show-toplevel").stdout.strip())
        directory = args.map.resolve()
        args.out = args.out.resolve()
        os.chdir(root)
        report["head"] = git("rev-parse", "HEAD").stdout.strip()
        report["tree"] = git("rev-parse", "HEAD^{tree}").stdout.strip()
        assert_clean(report["head"])
        if args.out.is_relative_to(root):
            raise Refusal("CONTROL_NOT_APPLIED", "The evidence directory must be outside the tested checkout")
        rows = read_map(directory, args.check)
        report["sha256"] = rows[0].check_sha256
        report["bazel_version"] = tool_version("bazel")
        report["go_version"] = tool_version("go")
        with tempfile.TemporaryDirectory(prefix="check-proofs-") as work:
            run_rows(rows, report, root, Path(work), args.treatment_only, issues)
        assert_clean(report["head"])
    except Refusal as error:
        issues.append((error.reason, str(error)))
    except (OSError, ValueError, TypeError, csv.Error, ElementTree.ParseError, subprocess.CalledProcessError) as error:
        issues.append(("UNMAPPED", str(error)))
    reason, detail = next((issue for issue in issues if issue[0] in ABSENCE), issues[0] if issues else (None, None))
    report.update(reason=reason, detail=detail, issues=[{"reason": r, "detail": d} for r, d in issues],
                  outcome="absent" if reason in ABSENCE else "failed" if reason else "passed",
                  seconds=round(time.monotonic() - started, 3))
    save_report(args, report)
    if reason:
        print(f"{reason}: {detail}", file=sys.stderr)
    else:
        print(f"passed: {args.check} ({report['seconds']:.3f}s)")
    return int(reason is not None)


def branch_checks(path, branch):
    if not path.is_file():
        return []
    with path.open(newline="", encoding="utf-8") as stream:
        for name, checks in csv.reader(stream, delimiter="\t"):
            if name == branch:
                return split_list(checks)
    return []


def plan(args):
    inventory = sorted(path.stem for path in args.map.glob("*.tsv") if path.name != "branches.tsv")
    if args.event == "pull_request":
        wanted = branch_checks(args.map / "branches.tsv", args.branch)
    elif args.event == "workflow_dispatch":
        wanted = split_list(args.checks)
    else:
        wanted = ["*"]
    selected = inventory if wanted == ["*"] else sorted(set(wanted))
    matrix, unfinished, notes = [], [], []
    for check in selected:
        try:
            rows = read_map(args.map, check)
            if not any(row.role == "treatment" for row in rows):
                notes.append((check, "no treatment"))
            elif any(row.runner != "bazel" for row in rows):
                notes.append((check, "unavailable runner"))
            elif not any(row.role != "treatment" for row in rows):
                notes.append((check, "no controls"))
            elif not (args.map / f"{check}.complete").is_file():
                notes.append((check, "missing completion marker"))
            else:
                matrix.append({"check": check, "probe": ""})
                continue
            if args.event != "pull_request" and any(row.role == "treatment" and row.runner == "bazel" for row in rows):
                unfinished.append(check)
        except (Refusal, csv.Error, UnicodeError, TypeError) as error:
            notes.append((check, str(error)))
    parts = min(4, len(unfinished), 256 - len(matrix))
    if len(matrix) > 256 or (unfinished and not parts):
        raise Refusal("UNMAPPED", "The check plan exceeds GitHub Actions' 256-leg matrix limit")
    for index in range(parts):
        matrix.append({"check": "", "probe": ",".join(unfinished[index::parts]), "part": index + 1})
    for check, note in notes:
        print(f"{check}: {note}", file=sys.stderr)
    if summary := os.environ.get("GITHUB_STEP_SUMMARY"):
        Path(summary).write_text("### Check proofs\n\n" + f"{len(matrix) - max(parts, 0)} complete checks.\n\n"
                                 + "".join(f"- `{check}` — {note}\n" for check, note in notes), encoding="utf-8")
    print(json.dumps({"include": matrix}, separators=(",", ":")))
    return 0


def main():
    parser = argparse.ArgumentParser(description="Run or plan the mapped check proofs at the checked-out commit.")
    commands = parser.add_subparsers(required=True)
    runner = commands.add_parser("run")
    runner.add_argument("check")
    runner.add_argument("--map", type=Path, required=True)
    runner.add_argument("--out", type=Path, required=True)
    runner.add_argument("--treatment-only", action="store_true")
    runner.set_defaults(function=run)
    planner = commands.add_parser("plan")
    planner.add_argument("--map", type=Path, required=True)
    planner.add_argument("--event", choices=["push", "pull_request", "workflow_dispatch"], required=True)
    planner.add_argument("--branch", default="")
    planner.add_argument("--checks", default="")
    planner.set_defaults(function=plan)
    args = parser.parse_args()
    try:
        return args.function(args)
    except Refusal as error:
        print(f"{error.reason}: {error}", file=sys.stderr)
        return 1


def interrupted(number, _frame):
    raise Refusal("CONTROL_CRASH", f"Interrupted by {signal.Signals(number).name}")


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, interrupted)
    signal.signal(signal.SIGINT, interrupted)
    sys.exit(main())
