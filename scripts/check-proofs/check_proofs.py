import argparse
from collections import defaultdict
import csv
from dataclasses import dataclass, field, replace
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


# In a Bun row, a comma followed by a space belongs to the subtest title.
HEADER = "check_sha256 runner target test subtests role fault_id patch".split()
CHECK_ID = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9_-]*\Z")
LABEL = re.compile(r"//[a-zA-Z0-9_./+~-]*:[a-zA-Z0-9_./+~-]+\Z")
RUNNERS = {"bazel", "bun"}
GO_TEST = re.compile(r"(?:Test|Example|Benchmark|Fuzz)(?:[A-Z0-9_]|$)")
GO_PROGRESS = re.compile(r"^=== (RUN|NAME|CONT|PAUSE)\s+(.*)$")
GO_END = re.compile(r"^\s*--- (PASS|FAIL|SKIP): (.*) \([\d.]+s\)$")
GO_DIAGNOSTIC = re.compile(r"^\s+\S+\.go:[0-9]+:(?:[ \t]+(\S.*))?[ \t]*$")
GO_CONTINUATION = " " * 8
GO_FILTER_REJECTION = re.compile(
    r"(?m)^[\w-]+: the test ran with -test\.run=.+, a test-name filter, instead of the complete assertions$"
)
CRASH = re.compile(r"(?mi)^(?:panic:|fatal error:|runtime error:|signal:|SIG(?:SEGV|ABRT|KILL|BUS)\b|Test timed out\b|error:.*timed out\b)")
BUN_ASSERTION = re.compile(r"\bAssertionError\b|^error: expect\(|\bExpected (?:number of calls|asymmetric matcher):|\bExpected:.*\bReceived:", re.M | re.S)
BUN_RAN = re.compile(r"(?m)^Ran (\d+) tests? across (\d+) files?\.")
BUN_ERRORS = re.compile(r"(?mi)^\s*[1-9]\d* errors?\s*$|^(?:error: )?unhandled (?:promise |test )?(?:rejection|exception|error)")
BUN_META = re.compile(r"([\\^$.*+?()[\]{}|])")
BUN_MATCHER_DIFF = re.compile(r"(?m)^- Expected +- [0-9]+\n\+ Received +\+ [0-9]+\n?\Z")
ABSENCE = {"UNMAPPED", "ABSENT", "SKIPPED", "CACHED_RESULT", "CONTROL_NOT_APPLIED", "NOT_RUNNABLE_HERE", "CONTROLS_MISSING"}
CASE_NAME_LIMIT = 300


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
        children = split_subtests(self.subtests, self.go)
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
        return go_filter(self.names[1:] or [self.test])


def go_filter(names):
    names = list(dict.fromkeys(names))
    tests = [re.escape(name) for name in names if "/" not in name]
    nested = ["/".join(f"^{re.escape(part)}$" for part in name.split("/")) for name in names if "/" in name]
    pattern = "|".join(([f"^({'|'.join(tests)})$"] if tests else []) + nested)
    return f"--test_arg=-test.run={pattern}", "--test_arg=-test.v", f"--test_env=LEGION_GO_SHARD_FILTER={pattern}"


def split_list(value, separator=","):
    return [piece.strip() for piece in re.split(separator, value) if piece.strip() not in {"", "-"}]


def split_subtests(value, go):
    return split_list(value, r",(?!_)" if go else r",(?![_ ])")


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
        if row.role == "control_case" and row.runner in RUNNERS and not split_subtests(row.subtests, row.go):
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


def go_message_line(raw):
    text, opens, closes, index = [], False, False, 0
    while index < len(raw):
        char = raw[index]
        if char == "\x1b" and index + 1 < len(raw):
            text.append(raw[index + 1])
            index += 2
            continue
        if char == "\x0f" and index == 0:
            opens = True
        elif char == "\x0e" and index == len(raw) - 1:
            closes = True
        else:
            text.append(char)
        index += 1
    return "".join(text), opens, closes


def go_cases(log):
    ran, ends = defaultdict(int), defaultdict(list)
    assertions, messages = defaultdict(list), {}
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
            messages.pop(name, None)
            current = None
        elif runner_line and line in {"PASS", "FAIL"}:
            package_end = line
        elif current and not runner_line:
            text, opens, closes = go_message_line(raw)
            if opens:
                messages[current] = [text]
            elif current in messages and text.startswith(GO_CONTINUATION):
                messages[current].append(text)
            elif current in messages:
                del messages[current]
                continue
            else:
                continue
            if closes:
                message = messages.pop(current)
                diagnostic = GO_DIAGNOSTIC.match(message[0])
                if diagnostic and (diagnostic[1] or any(part.strip() for part in message[1:])):
                    assertions[current].append("\n".join(part.strip() for part in message))
    cases = {}
    for name, outcomes in ends.items():
        if ran[name] != 1 or len(outcomes) != 1:
            continue
        cases[name] = (outcomes[0], tuple(assertions[name]))
    return cases, package_end


def bun_failure_details(failure, assertion_count):
    message = failure.get("message", "")
    body = "".join(failure.itertext())
    words = f"{message}\n{body}"
    if CRASH.search(words):
        return (), True
    if (failure.get("type") == "Error" and re.fullmatch(r"[1-9][0-9]*", assertion_count)
            and BUN_MATCHER_DIFF.search(message) and body.startswith(f"Error: {message}")):
        return (body.removeprefix("Error: ").rstrip("\n"),), False
    assertion = BUN_ASSERTION.search(words)
    if assertion:
        return (words[assertion.start():].rstrip("\n"),), False
    return (), False


def xml_cases(xml, native_file=None):
    if not xml:
        return {}, False, None
    root = ElementTree.fromstring(xml)
    results = defaultdict(list)
    crashed = False
    first_failed = None

    def collect(node, suites):
        nonlocal crashed, first_failed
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
            crashed = True
            result = ("fail", ())
        elif failure is not None:
            messages, crash = bun_failure_details(failure, node.get("assertions", ""))
            crashed |= crash
            result = ("fail", messages)
        elif node.find("skipped") is not None or node.get("status") in {"notrun", "skipped", "disabled"}:
            result = ("skip", ())
        else:
            result = ("pass", ())
        display_suites = suites[1:] if suites and suites[0] == node.get("file") else suites
        display_name = " > ".join([*display_suites, name])
        if first_failed is None and result[0] == "fail":
            first_failed = display_name
        titles = {display_name, " > ".join([*suites, name]), " ".join([*suites, name])}
        if native_file is None:
            titles.add(name)
        for title in titles:
            results[title].append(result)

    collect(root, [])
    return {name: items[0] for name, items in results.items() if len(items) == 1}, crashed, first_failed


@dataclass
class TestRun:
    code: int
    statuses: list
    cases: dict
    crash: bool
    complete: bool
    diagnostic: str | None
    cached_locally: list = field(default_factory=list)
    cached_remotely: list = field(default_factory=list)
    filter_rejected: bool = False

    @property
    def cached(self):
        return any(self.cached_locally) or any(self.cached_remotely)


def diagnostic_case_name(name):
    name = redact_output(name)
    if len(name) > CASE_NAME_LIMIT:
        return name[:CASE_NAME_LIMIT - 1] + "…"
    return name


def target_failure_line(log):
    lines = [line.strip("\x16\x0e\x0f \t") for line in log.split("\n")]
    end = max((index for index, line in enumerate(lines) if GO_END.match(line)), default=-1)
    return next((line for line in lines[end + 1:] if line and line not in {"PASS", "FAIL"}
                 and not line.startswith("===")), None)


def read_attempts(events, target, go, code):
    observed = TestRun(code, [], {}, False, False, None)
    cases = defaultdict(list)
    if not events.is_file():
        return observed
    with events.open(encoding="utf-8") as stream:
        for line in stream:
            event = json.loads(line)
            event_id = event.get("id", {})
            if "buildFinished" in event_id:
                observed.complete = event.get("finished", {}).get("exitCode", {}).get("code", 0) == code
            if event_id.get("testResult", {}).get("label") != target:
                continue
            result = event.get("testResult", {})
            observed.statuses.append(result.get("status", ""))
            observed.cached_locally.append(bool(result.get("cachedLocally")))
            observed.cached_remotely.append(bool((result.get("executionInfo") or {}).get("cachedRemotely")))
            if observed.cached:
                continue
            reports = {}
            for item in result.get("testActionOutput", []):
                uri = urlsplit(item.get("uri", ""))
                if item.get("name") in {"test.log", "test.xml"} and uri.scheme == "file" and not uri.netloc:
                    path = Path(unquote(uri.path))
                    if path.is_file():
                        reports[item["name"]] = path.read_text(encoding="utf-8", errors="replace")
            log = reports.get("test.log", "")
            observed.crash |= bool(CRASH.search(log))
            if go:
                if observed.statuses[-1] == "FAILED":
                    observed.diagnostic = observed.diagnostic or target_failure_line(log)
                reported, terminal = go_cases(log)
                if terminal == "PASS" and not observed.crash and GO_FILTER_REJECTION.search(log):
                    observed.filter_rejected = True
                required = {"PASSED": "PASS", "FAILED": "FAIL"}.get(observed.statuses[-1])
                if required is not None and terminal != required and reported:
                    observed.crash = True
            else:
                reported, crashed, first_failed = xml_cases(reports.get("test.xml"))
                observed.crash |= crashed
                if observed.statuses[-1] == "FAILED" and first_failed and not observed.diagnostic:
                    observed.diagnostic = f"Bun case failed: {diagnostic_case_name(first_failed)}"
            for name, finding in reported.items():
                cases[name].append(finding)
    if observed.cached:
        cases, observed.diagnostic = {}, None
    observed.cases = {name: items[0] for name, items in cases.items() if len(items) == 1}
    return observed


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
    test_flags = row.flags if test_flags is None else test_flags
    command = ["bazel", *startup, "test", row.target, "--config=ci", "--nocache_test_results", "--flaky_test_attempts=1",
               "--runs_per_test=1", "--remote_download_minimal", "--build_event_json_file_path_conversion=false",
               *flags, f"--build_event_json_file={events}", *test_flags]
    started = time.monotonic()
    run = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
    receipt = {"argv": command, "exit": run.returncode, "seconds": round(time.monotonic() - started, 3)}
    commands.append(receipt)
    try:
        observed = read_attempts(events, row.target, row.go, run.returncode)
    except (OSError, ValueError, ElementTree.ParseError) as error:
        receipt["report_error"] = str(error)
        observed = TestRun(run.returncode, [], {}, True, False, None)
    receipt.update(statuses=observed.statuses, cached_locally=observed.cached_locally,
                   cached_remotely=observed.cached_remotely)
    if run.returncode and not observed.cached:
        if observed.diagnostic:
            observed.diagnostic = redact_output(observed.diagnostic)
        receipt["diagnostic"] = observed.diagnostic or redact_output("\n".join(run.stdout.splitlines()[-20:]))
    return observed


def run_baseline(row, directory, report, flags, names, results):
    key = (row.target, flags)
    whole_flags = ("--test_arg=-test.v",)
    whole_key = (row.target, whole_flags)
    if row.go and whole_key in results:
        return results[whole_key]
    if key in results:
        return results[key]

    commands = report["commands"]
    observed = run_bazel(row, directory, commands, flags)
    assert_clean(report["head"])
    if (row.go and flags and observed.filter_rejected and observed.complete and observed.code == 3
            and set(observed.statuses) == {"FAILED"} and all(case_end(observed, name) == "pass" for name in names)):
        commands[-1]["filter_rejected"] = True
        observed = run_bazel(row, directory, commands, whole_flags)
        assert_clean(report["head"])
        commands[-1]["baseline_scope"] = "whole_target"
        key = whole_key
    results[key] = observed
    return observed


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
        xml = output.read_text(encoding="utf-8") if output.is_file() else ""
        cases, xml_crash, first_failed = xml_cases(xml, native_file=file)
        end, messages = cases.get(name, ("absent", ()))
        ran = BUN_RAN.findall(run.stdout)
        expected_count = "1" if end in {"pass", "fail"} else "0"
        complete = ran == [(expected_count, "1")] and run.returncode in {0, 1}
        crashed = xml_crash or bool(CRASH.search(run.stdout) or BUN_ERRORS.search(run.stdout))
        if end != "absent":
            observed.cases[name] = end, messages
        status = {"pass": "PASSED", "fail": "FAILED", "skip": "SKIPPED"}.get(end)
        if status:
            observed.statuses.append(status)
        receipt["statuses"] = [status] if status else []
        if run.returncode or not complete:
            if first_failed:
                receipt["diagnostic"] = f"Bun case failed: {diagnostic_case_name(first_failed)}"
            else:
                receipt["diagnostic"] = redact_output("\n".join(run.stdout.splitlines()[-20:]))
            observed.diagnostic = observed.diagnostic or receipt["diagnostic"]
        observed.code = max(observed.code, 3 if run.returncode == 1 and end == "fail" else abs(run.returncode))
        observed.complete &= complete
        observed.crash |= crashed
    return observed


def expected_cases(observed, names, control, expect=None):
    if observed.cached:
        return "CACHED_RESULT"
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
    if "FAILED" not in observed.statuses:
        return "CONTROL_CRASH"
    if any(not observed.cases[name][1] for name in names):
        return "CONTROL_NO_OWN_FAILURE"
    if expect is not None and any(expect_line(observed.cases[name][1], expect) is None for name in names):
        return "CONTROL_WRONG_FAILURE"
    return None


def no_own_failure_detail(observed, names, go):
    details = []
    for name in names:
        if observed.cases[name][1]:
            continue
        detail = f"{name} has no assertion of its own."
        if go:
            failed = (case for case, (end, _) in observed.cases.items()
                      if end == "fail" and case.startswith(f"{name}/"))
            subtest = min(failed, key=lambda case: not observed.cases[case][1], default=None)
            if subtest is not None:
                detail += f" {diagnostic_case_name(subtest)} failed."
        details.append(detail)
    return " ".join(details)


def expect_line(messages, expect):
    for message in messages:
        lines = message.split("\n")
        if expect.search(lines[0]):
            return lines[0]
        found = expect.search(message)
        if found:
            return lines[message.count("\n", 0, found.start())]
    return None


def case_end(observed, name):
    return "cached" if observed.cached else observed.cases.get(name, ("absent", None))[0]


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
    expectations = re.findall(r"^Expect:[ \t]+(.+)$", preamble, re.MULTILINE)
    if len(expectations) != 1:
        raise Refusal("CONTROL_WRONG_FAILURE", f"Patch {row.patch!r} needs one Expect line before its diff")
    try:
        expect = re.compile(expectations[0])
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
                           "applied": False, "first_failing_line": None, "expect_line": None} for key in faults}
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
        reason = expected_cases(observation, names, phase == "fault", expect)
        for case in case_slots[(row, phase)]:
            case["end"] = case_end(observation, case["case"])
        if reason:
            detail = f"{row.target} {' '.join(names)} ({phase})"
            if reason == "TARGET_RED":
                detail += f": {observation.diagnostic or 'Test command exited ' + str(observation.code)}"
            elif reason == "CONTROL_NO_OWN_FAILURE":
                detail += f": {redact_output(no_own_failure_detail(observation, names, row.go))}"
            elif reason == "ABSENT" and row.go and row.test in observation.cases:
                missing = [name for name in names if name != row.test and case_end(observation, name) == "absent"]
                if missing:
                    detail = f"{row.target} ({phase}): {', '.join(missing)}: no such subtest; is there a comma in its name?"
            line = next((observation.cases[name][1][0].splitlines()[0] for name in names
                         if name in observation.cases and observation.cases[name][0] == "fail"
                         and observation.cases[name][1]), observation.diagnostic)
            report["first_failing_line"] = report.get("first_failing_line") or line or detail
            issues.append((reason, detail))
        return reason

    baseline = packed_baseline if packed_baseline is not None else {}
    for row, phase, names in case_plan(rows):
        if phase == "baseline":
            if packed_baseline is not None:
                observed = packed_baseline[row.target, row.flags]
            elif row.runner == "bun":
                observed = execute(row, baseline)
                assert_clean(report["head"])
            else:
                observed = run_baseline(row, temporary, report, row.flags, names, baseline)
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
                    end, found = ("cached", ()) if observed.cached else observed.cases.get(name, ("absent", ()))
                    if end != "fail" or not found:
                        continue
                    if not fault["first_failing_line"]:
                        fault["first_failing_line"] = found[0].splitlines()[0]
                    line = expect_line(found, expect)
                    if line and not fault["expect_line"] and line != fault["first_failing_line"]:
                        fault["expect_line"] = line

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
    if any(command.get("baseline_scope") == "whole_target" for command in report["commands"]):
        lines.extend(["", "Ran the whole target for each baseline whose guard rejected the name filter."])
    for fault in report["faults"]:
        lines.extend(["", f"- `{fault['id']}` {'applied' if fault['applied'] else 'did not apply'}"])
        for line in (fault["first_failing_line"], fault["expect_line"]):
            if line:
                lines.extend(["", "      " + line])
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
    failed_targets = 0
    baselines = {}
    with tempfile.TemporaryDirectory(prefix="check-proofs-") as work:
        for key in sorted(groups)[args.part - 1::args.parts]:
            items = groups[key]
            rows = [row for _, row in items]
            flags = packed_flags(rows)
            requested = {name for row in rows for name in row.names}
            result = run_baseline(rows[0], Path(work), report, flags, requested, baselines)
            reason = expected_cases(result, requested, control=False)
            failed_targets += bool(reason)
            if reason in {"CACHED_RESULT", "TARGET_RED"}:
                report["red_targets"].append({"target": key[0], "reason": reason, "first_failing_line": result.diagnostic})
            for check, row in items:
                for name in row.names:
                    end = case_end(result, name)
                    report["cases"].append({"check_id": check, "target": row.target, "case": name, "end": end})
            artifact.write_text(redact_output(json.dumps(report, indent=2)) + "\n", encoding="utf-8")
    counts = {end: sum(case["end"] == end for case in report["cases"]) for end in ("pass", "fail", "skip", "absent", "cached")}
    outcome = ("absent" if counts["absent"] or counts["skip"] or counts["cached"]
               else "failed" if failed_targets or counts["fail"] else "passed")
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
    names = sorted({name for row in rows if row.go for name in (row.names[1:] or [row.test])})
    return go_filter(names) if names else ()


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
    local_rows, baseline, attempts = defaultdict(list), {}, {}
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
                names = {name for row in rows for name in row.names}
                result = run_baseline(rows[0], temporary, report, packed_flags(rows), names, attempts)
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
    rows = {}
    with path.open(newline="", encoding="utf-8") as stream:
        for name, checks in csv.reader(stream, delimiter="\t"):
            rows.setdefault(name, checks)
    return split_list(rows.get(branch, rows.get("*", "")))


def plan(args):
    after_merge = args.map / "after-merge.tsv"
    inventory = sorted(path.stem for path in args.map.glob("*.tsv") if path.name not in {"branches.tsv", after_merge.name})
    named_on_push = set(after_merge.read_text(encoding="utf-8").split()) if args.event == "push" and after_merge.is_file() else set()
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
                if args.event != "push" or check in named_on_push:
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
        packs = [{"check": "", "pack": ",".join(selected), "part": part, "parts": parts}
                 for part in range(1, parts + 1)]
        if len(matrix) + len(packs) > 256:
            raise Refusal("UNMAPPED", "The check plan exceeds GitHub Actions' 256-leg matrix limit")
        for leg in packs:
            keys = sorted(targets)[leg["part"] - 1::parts]
            if any(key[0] == "bun" for key in keys):
                leg["bun"] = True
        matrix = packs + matrix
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
