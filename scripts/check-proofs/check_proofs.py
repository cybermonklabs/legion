import argparse
from collections import defaultdict
import csv
from dataclasses import dataclass, replace
import hashlib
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
RUNNERS = {"bazel", "bun"}
GO_TEST = re.compile(r"(?:Test|Example|Benchmark|Fuzz)(?:[A-Z0-9_]|$)")
GO_PROGRESS = re.compile(r"^=== (RUN|NAME|CONT|PAUSE)\s+(.*)$")
GO_END = re.compile(r"^\s*--- (PASS|FAIL|SKIP): (.*) \([\d.]+s\)$")
GO_DIAGNOSTIC = re.compile(r"^\s+\S+\.go:[0-9]+:\s+\S")
CRASH = re.compile(r"(?mi)^(?:panic:|fatal error:|runtime error:|signal:|SIG(?:SEGV|ABRT|KILL|BUS)\b|Test timed out\b|error:.*timed out\b)")
BUN_ASSERTION = re.compile(r"\bAssertionError\b|^error: expect\(|\bExpected (?:number of calls|asymmetric matcher):|\bExpected:.*\bReceived:", re.M | re.S)
BUN_RAN = re.compile(r"(?m)^Ran (\d+) tests? across (\d+) files?\.")
BUN_ERRORS = re.compile(r"(?mi)^\s*[1-9]\d* errors?\s*$|^(?:error: )?unhandled (?:promise |test )?(?:rejection|exception|error)")
BUN_META = re.compile(r"([\\^$.*+?()[\]{}|])")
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
        children = split_subtests(self.subtests)
        if self.go:
            return [self.test, *(f"{self.test}/{item}" for item in children)]
        return [f"{self.test} > {item}" for item in children] or [self.test]

    @property
    def control_names(self):
        return (self.names[1:] or self.names) if self.go else self.names

    @property
    def go(self):
        return self.runner == "bazel" and bool(GO_TEST.match(self.test)) and "bun_test" not in self.target

    @property
    def flags(self):
        if self.runner == "bun":
            return tuple(self.names)
        if not self.go:
            return ()
        names = self.names[1:] or [self.test]
        pattern = "|".join("/".join(f"^{re.escape(part)}$" for part in name.split("/")) for name in names)
        return f"--test_arg=-test.run={pattern}", "--test_arg=-test.v"


def split_list(value, separator=","):
    return [piece.strip() for piece in re.split(separator, value) if piece.strip() not in {"", "-"}]


def split_subtests(value):
    return split_list(value, r",(?!_)")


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
        rows = [Row(*(value if value != "-" else "" for value in entry)) for entry in entries if entry]
    rows = [replace(row, role="control") if row.role == "control_patch" else row for row in rows]
    if not rows:
        raise Refusal("UNMAPPED", f"No rows in {path.name}")
    if len({row.check_sha256 for row in rows}) != 1 or not re.fullmatch(r"[0-9a-f]{64}", rows[0].check_sha256):
        raise Refusal("UNMAPPED", f"Expected one SHA-256 for {check}")
    for row in rows:
        if row.role not in {"treatment", "control_case", "control"} or row.runner not in RUNNERS | {"none", "script", "go"}:
            raise Refusal("UNMAPPED", f"Unknown role or runner in {path.name}")
        if row.runner == "bazel" and (not LABEL.fullmatch(row.target) or not row.test):
            raise Refusal("UNMAPPED", f"Invalid Bazel target or case in {path.name}")
        if row.runner == "bun" and (not row.target or not row.test or Path(row.target).is_absolute() or ".." in Path(row.target).parts):
            raise Refusal("UNMAPPED", f"Invalid Bun file or case in {path.name}")
        if row.role == "control_case" and row.runner in RUNNERS and not split_subtests(row.subtests):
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
    ran, ends = defaultdict(int), defaultdict(list)
    assertions = defaultdict(list)
    current, package_end = None, None
    framed = "\x16=== RUN" in log
    for raw in log.split("\n"):
        line = raw.lstrip("\x16").replace("\x0f", "").replace("\x0e", "")
        runner_line = raw.startswith("\x16") or not framed
        progress = GO_PROGRESS.match(line) if runner_line else None
        end = GO_END.match(line) if runner_line else None
        if progress:
            action, name = progress.groups()
            current = None if action == "PAUSE" else name
            if action == "RUN":
                ran[name] += 1
        elif end:
            status, name = end.groups()
            ends[name].append(status.lower())
            current = None
        elif runner_line and line in {"PASS", "FAIL"}:
            package_end = line
        elif current and "\x0f" in raw and GO_DIAGNOSTIC.match(line):
            assertions[current].append(line.strip())
    cases = {}
    for name, outcomes in ends.items():
        if ran[name] != 1 or len(outcomes) != 1:
            continue
        cases[name] = (outcomes[0], "\n".join(assertions[name]) or None)
    return cases, package_end


def xml_cases(xml, native_file=None):
    if not xml:
        return {}
    root = ElementTree.fromstring(xml)
    results = defaultdict(list)

    def collect(node, suites):
        if node.tag == "testsuite" and node.get("name"):
            file_suite = native_file is not None and node.get("line") is None and node.get("name") == node.get("file")
            if not file_suite:
                suites = [*suites, node.get("name")]
        if node.tag != "testcase":
            for child in node:
                collect(child, suites)
            return
        if native_file is not None and Path(node.get("file", "")).resolve() != native_file:
            return
        name = node.get("name", "")
        failure = node.find("failure")
        if node.find("error") is not None:
            result = ("fail", None)
        elif failure is not None:
            words = "\n".join([failure.get("message", ""), "".join(failure.itertext())])
            assertion = BUN_ASSERTION.search(words)
            result = ("fail", words[assertion.start():] if assertion and not CRASH.search(words) else None)
        elif node.find("skipped") is not None or node.get("status") in {"notrun", "skipped", "disabled"}:
            result = ("skip", None)
        else:
            result = ("pass", None)
        titles = {" > ".join([*suites, name]), " ".join([*suites, name])}
        if native_file is None:
            titles.add(name)
        for title in titles:
            results[title].append(result)

    collect(root, [])
    return {name: items[0] for name, items in results.items() if len(items) == 1}


@dataclass
class TestRun:
    code: int
    statuses: list
    cases: dict
    crash: bool
    complete: bool
    diagnostic: str | None


def target_failure_line(log):
    lines = [line.strip("\x16\x0e\x0f \t") for line in log.split("\n")]
    end = max((index for index, line in enumerate(lines) if GO_END.match(line)), default=-1)
    return next((line for line in lines[end + 1:] if line and line not in {"PASS", "FAIL"}
                 and not line.startswith("===")), None)


def read_attempts(events, target, go, code):
    statuses, cases = [], defaultdict(list)
    crash, complete = False, False
    diagnostic = None
    if not events.is_file():
        return statuses, {}, crash, complete, diagnostic
    with events.open(encoding="utf-8") as stream:
        for line in stream:
            event = json.loads(line)
            event_id = event.get("id", {})
            if "buildFinished" in event_id:
                complete = event.get("finished", {}).get("exitCode", {}).get("code", 0) == code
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
            if statuses[-1] == "FAILED":
                diagnostic = diagnostic or target_failure_line(log)
            crash |= bool(CRASH.search(log))
            if go:
                reported, terminal = go_cases(log)
                required = {"PASSED": "PASS", "FAILED": "FAIL"}.get(statuses[-1])
                if required is not None and terminal != required and reported:
                    crash = True
            else:
                reported = xml_cases(reports.get("test.xml"))
            for name, finding in reported.items():
                cases[name].append(finding)
    return statuses, {name: items[0] for name, items in cases.items() if len(items) == 1}, crash, complete, diagnostic


def tool_version(tool):
    try:
        command = ["go", "version"] if tool == "go" else [tool, "--version"]
        return subprocess.check_output(command, stderr=subprocess.DEVNULL, text=True).strip()
    except (OSError, subprocess.CalledProcessError):
        return None


def run_bazel(row, directory, commands, test_flags=None):
    events = directory / "events.json"
    events.unlink(missing_ok=True)
    startup = shlex.split(os.environ.get("CHECK_PROOFS_BAZEL_STARTUP", ""))
    flags = shlex.split(os.environ.get("CHECK_PROOFS_BAZEL_FLAGS", ""))
    command = ["bazel", *startup, "test", row.target, "--config=ci", "--flaky_test_attempts=1",
               "--runs_per_test=1", "--remote_download_minimal", "--build_event_json_file_path_conversion=false",
               *flags, f"--build_event_json_file={events}", *(row.flags if test_flags is None else test_flags)]
    started = time.monotonic()
    run = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
    receipt = {"argv": command, "exit": run.returncode, "seconds": round(time.monotonic() - started, 3)}
    commands.append(receipt)
    try:
        statuses, cases, crash, complete, diagnostic = read_attempts(events, row.target, row.go, run.returncode)
    except (OSError, ValueError, ElementTree.ParseError) as error:
        receipt["report_error"] = str(error)
        statuses, cases, crash, complete, diagnostic = [], {}, True, False, None
    receipt["statuses"] = statuses
    if run.returncode:
        receipt["diagnostic"] = diagnostic or "\n".join(run.stdout.splitlines()[-20:])
    return TestRun(run.returncode, statuses, cases, crash, complete, diagnostic)


def run_bun(row, directory, commands):
    file = Path(row.target).resolve()
    if not file.is_relative_to(Path.cwd()) or not file.is_file():
        return TestRun(0, [], {}, False, True, f"Bun test file {row.target!r} is missing")
    observed = TestRun(0, [], {}, False, True, None)
    for name in row.names:
        output = directory / "bun.xml"
        output.unlink(missing_ok=True)
        pattern = "^" + BUN_META.sub(r"\\\1", name.replace(" > ", " ")) + "$"
        command = ["bun", "test", f"./{row.target}", "-t", pattern, "--reporter=junit", f"--reporter-outfile={output}"]
        started = time.monotonic()
        run = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
        receipt = {"argv": command, "exit": run.returncode, "seconds": round(time.monotonic() - started, 3)}
        commands.append(receipt)
        cases = xml_cases(output.read_text(encoding="utf-8"), native_file=file) if output.is_file() else {}
        end, line = cases.get(name, ("absent", None))
        ran = BUN_RAN.findall(run.stdout)
        expected_count = "1" if end in {"pass", "fail"} else "0"
        complete = ran == [(expected_count, "1")] and run.returncode in {0, 1}
        crashed = bool(CRASH.search(run.stdout) or BUN_ERRORS.search(run.stdout))
        if end != "absent":
            observed.cases[name] = end, line
        status = {"pass": "PASSED", "fail": "FAILED", "skip": "SKIPPED"}.get(end)
        if status:
            observed.statuses.append(status)
        receipt["statuses"] = [status] if status else []
        if run.returncode or not complete:
            receipt["diagnostic"] = line or "\n".join(run.stdout.splitlines()[-20:])
            observed.diagnostic = observed.diagnostic or receipt["diagnostic"]
        observed.code = max(observed.code, 3 if run.returncode == 1 and end == "fail" else abs(run.returncode))
        observed.complete &= complete
        observed.crash |= crashed
    return observed


def expected_cases(observed, names, control, expect=None):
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
        if observed.complete and set(ends) == {"pass"} and (observed.code or set(observed.statuses) != {"PASSED"}):
            return "TARGET_RED"
        if not observed.complete or observed.crash or set(ends) != {"pass"}:
            return "TREATMENT_RED"
        return None
    if "pass" in ends or observed.code == 0:
        return "CONTROL_STAYS_GREEN"
    if "FAILED" not in observed.statuses or any(not observed.cases[name][1] for name in names):
        return "CONTROL_CRASH"
    if expect is not None and any(not expect.search(observed.cases[name][1]) for name in names):
        return "CONTROL_WRONG_FAILURE"
    return None


def fault_path(row, patch_root, directory):
    relative = Path(row.patch)
    if not relative.is_absolute() and ".." not in relative.parts:
        for root in (patch_root, directory):
            path = (root / relative).resolve()
            if path.is_relative_to(root) and path.is_file():
                return path
    raise Refusal("CONTROL_NOT_APPLIED", f"Patch {row.patch!r} is outside the map checkout or missing")


def input_digest(directory, check, rows, patch_root):
    digest = hashlib.sha256((directory / f"{check}.tsv").read_bytes())
    patches = {row.patch: row for row in rows if row.role == "control"}
    for name in sorted(patches):
        try:
            content = fault_path(patches[name], patch_root, directory).read_bytes()
        except (OSError, Refusal):
            return None
        digest.update(hashlib.sha256(content).digest())
    return digest.hexdigest()


def apply_fault(row, patch_root, directory, head, fault, execute):
    path = fault_path(row, patch_root, directory)
    patch = path.read_text(encoding="utf-8")
    preamble = patch.partition("diff --git ")[0]
    expectations = re.match(r"\AFault:[ \t]+\S[^\n]*\nExpect:[ \t]+(.+)\n", preamble)
    if not expectations:
        raise Refusal("CONTROL_WRONG_FAILURE", f"Patch {row.patch!r} needs Fault and Expect lines before its diff")
    try:
        expect = re.compile(expectations[1])
    except re.error as error:
        raise Refusal("CONTROL_WRONG_FAILURE", f"Patch {row.patch!r} has an invalid Expect regex: {error}") from error
    fault["expect"] = expect.pattern
    result = git("apply", "--index", "-", input_text=patch, check=False)
    if result.returncode:
        raise Refusal("CONTROL_NOT_APPLIED", f"Patch {row.patch!r} did not apply: {result.stderr.strip()}")
    try:
        if not git("diff", "--cached", "--name-only").stdout:
            raise Refusal("CONTROL_NOT_APPLIED", f"Patch {row.patch!r} made no change")
        fault["applied"] = True
        return execute(expect)
    finally:
        result = git("apply", "--index", "--reverse", "-", input_text=patch, check=False)
        if result.returncode:
            raise Refusal("CONTROL_NOT_APPLIED", f"Could not reverse patch {row.patch!r}: {result.stderr.strip()}")
        assert_clean(head)


def case_plan(rows):
    covered = defaultdict(set)
    for row in rows:
        if row.role != "control":
            covered[(row.target, row.flags)].update(row.names)
    for row in rows:
        if row.role != "control" or not set(row.names) <= covered[(row.target, row.flags)]:
            yield row, "baseline", row.names
        if row.role == "control":
            yield row, "fault", row.control_names


def run_rows(rows, report, patch_root, directory, temporary, probe, issues, *, packed_baseline=None):
    treatments = [row for row in rows if row.role == "treatment"]
    controls = [row for row in rows if row.role != "treatment"]
    if probe:
        rows = [row for row in treatments if row.runner in RUNNERS]
    case_slots = defaultdict(list)
    for row, phase, names in case_plan(rows):
        for name in names:
            case = {"role": row.role, "fault_id": row.fault_id, "target": row.target,
                    "phase": phase, "case": name, "end": "absent"}
            report["cases"].append(case)
            case_slots[(row, phase)].append(case)
    faults = defaultdict(list)
    for row in rows:
        if row.role != "treatment":
            faults[(row.role, row.fault_id, row.patch)].append(row)
    fault_reports = {key: {"kind": key[0], "id": key[1], "patch": key[2] or None,
                           "applied": False, "first_failing_line": None} for key in faults}
    report["faults"] = list(fault_reports.values())
    if packed_baseline is None:
        if not treatments:
            raise Refusal("UNMAPPED", "The map has no treatment")
        if not probe and any(row.runner not in RUNNERS for row in rows):
            raise Refusal("NOT_RUNNABLE_HERE", "The map needs an unavailable runner")
        if not probe and not controls:
            raise Refusal("CONTROLS_MISSING", "The map has no control")

    def execute(row, results):
        key = (row.target, row.flags)
        if key not in results:
            runner = run_bun if row.runner == "bun" else run_bazel
            results[key] = runner(row, temporary, report["commands"])
        return results[key]

    def record(row, phase, names, observation, expect=None):
        for case in case_slots[(row, phase)]:
            case["end"] = observation.cases.get(case["case"], ("absent", None))[0]
        reason = expected_cases(observation, names, phase == "fault", expect)
        if reason:
            detail = f"{row.target} {' '.join(names)} ({phase})"
            if reason == "TARGET_RED":
                detail += f": {observation.diagnostic or 'Test command exited ' + str(observation.code)}"
            line = next((observation.cases[name][1] for name in names
                         if name in observation.cases and observation.cases[name][0] == "fail"
                         and observation.cases[name][1]), observation.diagnostic)
            report["first_failing_line"] = report.get("first_failing_line") or (line.splitlines()[0] if line else detail)
            issues.append((reason, detail))
        return reason

    baseline = packed_baseline if packed_baseline is not None else {}
    for row, phase, names in case_plan(rows):
        if phase == "baseline":
            observed = execute(row, baseline)
            if packed_baseline is None:
                assert_clean(report["head"])
            reason = record(row, phase, names, observed)
            if row.role == "control_case" and reason is None:
                fault_reports[(row.role, row.fault_id, row.patch)]["applied"] = True
    for key, group in faults.items():
        kind, _, _ = key
        if kind != "control":
            continue
        fault = fault_reports[key]

        def replay(expect):
            replays = {}
            for row in group:
                observed = execute(row, replays)
                names = row.control_names
                record(row, "fault", names, observed, expect)
                for name in names:
                    end, line = observed.cases.get(name, ("absent", None))
                    if end == "fail" and line and not fault["first_failing_line"]:
                        fault["first_failing_line"] = line.splitlines()[0]

        try:
            apply_fault(group[0], patch_root, directory, report["head"], fault, replay)
        except Refusal as error:
            issues.append((error.reason, str(error)))
            assert_clean(report["head"])


def redact_output(text):
    temp = os.environ.get("RUNNER_TEMP")
    if not temp:
        return text
    values = set()
    for name in ("redact", "token"):
        path = Path(temp) / "build-service" / name
        if path.is_file():
            values.update(line for line in path.read_text(encoding="utf-8").splitlines() if line)
    if values:
        pattern = "|".join(re.escape(value) for value in sorted(values, key=len, reverse=True))
        text = re.sub(pattern, "[redacted]", text)
    return text


def save_report(args, report):
    output = args.out.resolve()
    output.mkdir(parents=True, exist_ok=True)
    (output / f"{args.check}.json").write_text(redact_output(json.dumps(report, indent=2)) + "\n", encoding="utf-8")
    provenance = f"Driver `{report['driver_head']}`."
    if report["driver_changed_in_pr"] is not None:
        provenance += " Pull request changes proof files." if report["driver_changed_in_pr"] else " Pull request leaves proof files unchanged."
    lines = [report["outcome"], provenance, "", f"`{args.check}` at `{report['head']}`"]
    if report["reason"]:
        lines.extend(["", f"**{report['reason']}**", "", report["detail"]])
    lines.extend(["", f"{len(report['cases'])} case results across {len(report['commands'])} Bazel calls."])
    for fault in report["faults"]:
        lines.extend(["", f"- `{fault['id']}` {'applied' if fault['applied'] else 'did not apply'}"])
        if fault["first_failing_line"]:
            lines.extend(["", "      " + fault["first_failing_line"]])
    summary = redact_output("\n".join(lines)) + "\n"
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
              "driver_changed_in_pr": {"true": True, "false": False}.get(os.environ.get("CHECK_PROOFS_DRIVER_CHANGED")),
              "map_head": os.environ.get("CHECK_PROOFS_MAP_HEAD"),
              "event": os.environ.get("GITHUB_EVENT_NAME"), "event_head": os.environ.get("GITHUB_SHA"),
              "run_id": os.environ.get("GITHUB_RUN_ID"), "job": os.environ.get("CHECK_PROOFS_JOB_NAME", os.environ.get("GITHUB_JOB")),
              "attempt": os.environ.get("GITHUB_RUN_ATTEMPT"), "mode": "treatment_only" if args.treatment_only else "proof",
              "bazel_version": None, "go_version": None, "commands": [], "cases": [], "faults": []}
    issues = []
    try:
        root = Path(git("rev-parse", "--show-toplevel").stdout.strip())
        patch_root = args.patch_root.resolve() if args.patch_root else root
        directory = args.map.resolve()
        args.out = args.out.resolve()
        os.chdir(root)
        report["head"] = git("rev-parse", "HEAD").stdout.strip()
        report["driver_head"] = report["driver_head"] or report["head"]
        report["map_head"] = report["map_head"] or report["driver_head"]
        report["tree"] = git("rev-parse", "HEAD^{tree}").stdout.strip()
        assert_clean(report["head"])
        if args.out.is_relative_to(root):
            raise Refusal("CONTROL_NOT_APPLIED", "The evidence directory must be outside the tested checkout")
        rows = read_map(directory, args.check)
        report["sha256"] = rows[0].check_sha256
        report["input_digest"] = input_digest(directory, args.check, rows, patch_root)
        report["bazel_version"] = tool_version("bazel")
        report["go_version"] = tool_version("go")
        with tempfile.TemporaryDirectory(prefix="check-proofs-") as work:
            run_rows(rows, report, patch_root, directory, Path(work), args.treatment_only, issues)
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


def probe(args):
    if not 1 <= args.part <= args.parts:
        raise Refusal("UNMAPPED", "The probe part is outside the planned partition")
    output = args.out.resolve()
    root = Path(git("rev-parse", "--show-toplevel").stdout.strip())
    if output.is_relative_to(root):
        raise Refusal("CONTROL_NOT_APPLIED", "The evidence directory must be outside the tested checkout")
    groups = defaultdict(list)
    for check in split_list(args.checks):
        for row in read_map(args.map, check):
            if row.role == "treatment" and row.runner == "bazel":
                groups[(row.target, row.go)].append((check, row))
    os.chdir(root)
    head = git("rev-parse", "HEAD").stdout.strip()
    assert_clean(head)
    report = {"mode": "treatment_only", "head": head, "commands": [], "cases": [], "red_targets": []}
    started = time.monotonic()
    output.mkdir(parents=True, exist_ok=True)
    artifact = output / f"unfinished-{args.part}.json"
    with tempfile.TemporaryDirectory(prefix="check-proofs-") as work:
        for key in sorted(groups)[args.part - 1::args.parts]:
            items = groups[key]
            rows = [row for _, row in items]
            result = run_bazel(rows[0], Path(work), report["commands"], packed_flags(rows))
            assert_clean(head)
            if result.code and result.cases and all(end == "pass" for end, _ in result.cases.values()):
                report["red_targets"].append({"target": key[0], "reason": "TARGET_RED", "first_failing_line": result.diagnostic})
            for check, row in items:
                for name in row.names:
                    end = result.cases.get(name, ("absent", None))[0]
                    report["cases"].append({"check_id": check, "target": row.target, "case": name, "end": end})
            artifact.write_text(redact_output(json.dumps(report, indent=2)) + "\n", encoding="utf-8")
    counts = {end: sum(case["end"] == end for case in report["cases"]) for end in ("pass", "fail", "skip", "absent")}
    failed_commands = sum(command["exit"] != 0 for command in report["commands"])
    outcome = "absent" if counts["absent"] or counts["skip"] else "failed" if failed_commands or counts["fail"] else "passed"
    report.update(outcome=outcome, counts=counts, seconds=round(time.monotonic() - started, 3))
    artifact.write_text(redact_output(json.dumps(report, indent=2)) + "\n", encoding="utf-8")
    summary = f"{outcome}\n\n{len(report['commands'])} Bazel calls, {counts}, {report['seconds']:.3f}s\n"
    (output / f"unfinished-{args.part}.md").write_text(summary, encoding="utf-8")
    if destination := os.environ.get("GITHUB_STEP_SUMMARY"):
        Path(destination).write_text(summary, encoding="utf-8")
    print(summary)
    return int(outcome != "passed")


def pack_key(row):
    return row.runner, row.target, row.go


def packed_flags(rows):
    selectors = sorted({row.flags[0].removeprefix("--test_arg=-test.run=") for row in rows if row.flags})
    return (f"--test_arg=-test.run={'|'.join(selectors)}", "--test_arg=-test.v") if selectors else ()


def map_status(rows, complete):
    if not any(row.role == "treatment" for row in rows):
        return "UNMAPPED", "The map has no treatment"
    if any(row.runner not in RUNNERS for row in rows):
        unavailable = sorted({row.target or row.runner for row in rows if row.runner not in RUNNERS})
        return "NOT_RUNNABLE_HERE", f"Unavailable runner: {', '.join(unavailable)}"
    if not any(row.role != "treatment" for row in rows):
        return "CONTROLS_MISSING", "The map has no control"
    if not complete:
        return "UNMAPPED", "The map is missing its completion marker"
    return None, None


def packed_rows(rows, reason):
    return [row for row in rows if row.runner in RUNNERS and (reason is None or row.role == "treatment")]


def pack(args):
    directory = args.map.resolve()
    output = args.out.resolve()
    root = Path(git("rev-parse", "--show-toplevel").stdout.strip())
    patch_root = args.patch_root.resolve() if args.patch_root else root
    if not 1 <= args.part <= args.parts or output.is_relative_to(root):
        raise Refusal("UNMAPPED", "Invalid packed proof partition or evidence directory")
    os.chdir(root)
    head = git("rev-parse", "HEAD").stdout.strip()
    assert_clean(head)
    report = {"head": head, "part": args.part, "parts": args.parts, "checks": {}, "commands": [],
              "driver_head": os.environ.get("CHECK_PROOFS_DRIVER_HEAD") or head,
              "map_head": os.environ.get("CHECK_PROOFS_MAP_HEAD") or head}
    groups = defaultdict(list)
    metadata = {}
    for check in split_list(args.checks):
        try:
            rows = read_map(directory, check)
        except (Refusal, OSError, ValueError, TypeError, csv.Error) as error:
            metadata[check] = (None, None, "UNMAPPED", str(error))
            continue
        reason, detail = map_status(rows, (directory / f"{check}.complete").is_file())
        digest = input_digest(directory, check, rows, patch_root) if reason is None else None
        metadata[check] = (rows[0].check_sha256, digest, reason, detail)
        for row in packed_rows(rows, reason):
            groups[pack_key(row)].append((check, row))
    local_rows, baseline = defaultdict(list), {}
    output.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="check-proofs-") as work:
        temporary = Path(work)
        for key in sorted(groups)[args.part - 1::args.parts]:
            rows = []
            for check, row in groups[key]:
                local_rows[check].append(row)
                rows.append(row)
            if key[0] == "bun":
                for row in rows:
                    if (row.target, row.flags) not in baseline:
                        baseline[row.target, row.flags] = run_bun(row, temporary, report["commands"])
                        assert_clean(head)
            else:
                result = run_bazel(rows[0], temporary, report["commands"], packed_flags(rows))
                assert_clean(head)
                for row in rows:
                    baseline[row.target, row.flags] = result
        for check, (digest, inputs, reason, detail) in metadata.items():
            if check not in local_rows and (args.part != 1 or reason is None):
                continue
            leg = {"sha256": digest, "input_digest": inputs, "head": head, "complete": reason is None,
                   "cases": [], "faults": [], "commands": report["commands"], "first_failing_line": None}
            leg["bun"] = any(row.runner == "bun" for row in local_rows[check])
            issues = []
            run_rows(local_rows[check], leg, patch_root, directory, temporary, False, issues, packed_baseline=baseline)
            reason, detail = issues[0] if issues else (reason, detail)
            leg.update(reason=reason, detail=detail, outcome="absent" if reason in ABSENCE else "failed" if reason else "passed")
            leg.pop("commands")
            report["checks"][check] = leg
        assert_clean(head)
    (output / f"pack-{args.part}.json").write_text(redact_output(json.dumps(report, indent=2)) + "\n", encoding="utf-8")
    return 0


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
        wanted = ["*"] if args.branch == "infra-3570/check-proofs" else branch_checks(args.map / "branches.tsv", args.branch)
    elif args.event == "workflow_dispatch":
        wanted = split_list(args.checks)
    else:
        wanted = ["*"]
    selected = inventory if wanted == ["*"] else sorted(set(wanted))
    matrix, unfinished, notes, targets = [], [], [], set()
    for check in selected:
        try:
            rows = read_map(args.map, check)
            reason, detail = map_status(rows, (args.map / f"{check}.complete").is_file())
            targets.update(pack_key(row) for row in packed_rows(rows, reason))
            if reason is None:
                leg = {"check": check, "probe": ""}
                if any(row.runner == "bun" for row in rows):
                    leg["bun"] = True
                matrix.append(leg)
            else:
                notes.append((check, detail))
            if reason and args.event == "workflow_dispatch" and any(row.role == "treatment" and row.runner == "bazel" for row in rows):
                unfinished.append(check)
        except (Refusal, csv.Error, UnicodeError, TypeError) as error:
            notes.append((check, str(error)))
    parts = min(4, len(unfinished), 256 - len(matrix))
    if args.event == "push":
        parts = min(4, max(1, len(targets))) if selected else 0
        matrix = [{"check": "", "pack": ",".join(selected), "part": part, "parts": parts}
                  for part in range(1, parts + 1)]
        for leg in matrix:
            keys = sorted(targets)[leg["part"] - 1::parts]
            if any(key[0] == "bun" for key in keys):
                leg["bun"] = True
    else:
        if len(matrix) > 256 or (unfinished and not parts):
            raise Refusal("UNMAPPED", "The check plan exceeds GitHub Actions' 256-leg matrix limit")
        for index in range(parts):
            matrix.append({"check": "", "probe": ",".join(unfinished), "part": index + 1, "parts": parts})
    for check, note in notes:
        print(f"{check}: {note}", file=sys.stderr)
    if args.event != "push" and (summary := os.environ.get("GITHUB_STEP_SUMMARY")):
        Path(summary).write_text("### Check proofs\n\n" + f"{sum(bool(leg['check']) for leg in matrix)} named jobs.\n\n"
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
    runner.add_argument("--patch-root", type=Path)
    runner.add_argument("--treatment-only", action="store_true")
    runner.set_defaults(function=run)
    packed = commands.add_parser("probe")
    packed.add_argument("--map", type=Path, required=True)
    packed.add_argument("--out", type=Path, required=True)
    packed.add_argument("--checks", required=True)
    packed.add_argument("--part", type=int, required=True)
    packed.add_argument("--parts", type=int, required=True)
    packed.set_defaults(function=probe)
    packed_main = commands.add_parser("pack")
    packed_main.add_argument("--map", type=Path, required=True)
    packed_main.add_argument("--out", type=Path, required=True)
    packed_main.add_argument("--patch-root", type=Path)
    packed_main.add_argument("--checks", required=True)
    packed_main.add_argument("--part", type=int, required=True)
    packed_main.add_argument("--parts", type=int, required=True)
    packed_main.set_defaults(function=pack)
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
