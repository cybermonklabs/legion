import argparse
from collections import Counter, defaultdict
import csv
from dataclasses import dataclass, field, replace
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
GO_TEST = re.compile(r"(?:Test|Example|Benchmark|Fuzz)(?:[A-Z0-9_]|$)")
GO_SHARD = re.compile(r"(.+)_shard_[0-9]+\Z")
GO_WHOLE_TARGET = ("--test_arg=-test.v",)
GO_PROGRESS = re.compile(r"^=== (RUN|NAME|CONT|PAUSE)\s+(.*)$")
GO_END = re.compile(r"^\s*--- (PASS|FAIL|SKIP): (.*) \([\d.]+s\)$")
GO_DIAGNOSTIC = re.compile(r"^\s+\S+\.go:[0-9]+:\s+\S")
GO_EMPTY_DIAGNOSTIC = re.compile(r"^\s+\S+\.go:[0-9]+:\s*$")
GO_CONTINUATION = " " * 8
GO_FILTER_REJECTION = re.compile(
    r"(?m)^[\w-]+: the test ran with -test\.run=.+, a test-name filter, instead of the complete assertions$"
)
CRASH = re.compile(r"(?mi)^(?:panic:|fatal error:|runtime error:|signal:|SIG(?:SEGV|ABRT|KILL|BUS)\b|Test timed out\b|error:.*timed out\b)")
BUN_MATCHER_HEADER = re.compile(r"(?:error: )?expect\(")
BUN_STACK = re.compile(r"(?m)^[ \t]+at[ \t]+\S")
ABSENCE = {"UNMAPPED", "ABSENT", "AMBIGUOUS_CASE", "SKIPPED", "CACHED_RESULT", "CONTROL_NOT_APPLIED",
           "NOT_RUNNABLE_HERE", "CONTROLS_MISSING"}
CASE_NAME_LIMIT = 300
INCLUDES = "includes.tsv"
MERGE_PROCEDURES = {"v-production", "v-done-tasks", "v-defect-beside-run", "v-records-combined"}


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
        return bool(GO_TEST.match(self.test)) and "bun_test" not in self.target

    @property
    def flags(self):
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
    if not rows:
        raise Refusal("UNMAPPED", f"No rows in {path.name}")
    if len({row.check_sha256 for row in rows}) != 1 or not re.fullmatch(r"[0-9a-f]{64}", rows[0].check_sha256):
        raise Refusal("UNMAPPED", f"Expected one SHA-256 for {check}")
    for row in rows:
        if row.role not in {"treatment", "control_case", "control"} or row.runner not in {"bazel", "none", "script"}:
            raise Refusal("UNMAPPED", f"Unknown role or runner in {path.name}")
        if row.runner == "bazel" and (not LABEL.fullmatch(row.target) or not row.test):
            raise Refusal("UNMAPPED", f"Invalid Bazel target or case in {path.name}")
        if row.role == "control_case" and row.runner == "bazel" and not split_subtests(row.subtests, row.go):
            raise Refusal("UNMAPPED", f"In-test control has no subtest in {path.name}")
        if row.role == "control" and (not row.fault_id or not row.patch):
            raise Refusal("CONTROL_NOT_APPLIED", f"Control has no fault id or patch in {path.name}")
    return rows


def read_inclusions(directory):
    path = directory / INCLUDES
    if not path.is_file():
        return {}
    included = {}
    with path.open(newline="", encoding="utf-8") as stream:
        for check, children in csv.reader(stream, delimiter="\t", strict=True):
            names = [check_name(child) for child in split_list(children)]
            if check_name(check) in included or not names or len(set(names)) != len(names):
                raise Refusal("UNMAPPED", f"Invalid included checks for {check}")
            included[check] = names
    for check, names in included.items():
        if any(name in included for name in names):
            raise Refusal("UNMAPPED", f"{check} must include checks with their own complete procedures")
    return included


def read_included_maps(directory, check, inclusions):
    names = inclusions.get(check, [])
    if check in {"v-merge", "v-merge-ordinary"} and set(names) != MERGE_PROCEDURES:
        raise Refusal("UNMAPPED", f"{check} needs {', '.join(sorted(MERGE_PROCEDURES))} in {INCLUDES}")
    maps = {}
    for name in names:
        if proof_marker(directory, name) != "complete":
            raise Refusal("UNMAPPED", f"Included check {name} needs a complete map")
        try:
            rows = read_map(directory, name)
        except Refusal as error:
            raise Refusal(error.reason, f"Included check {name}: {error}") from error
        if (any(row.runner != "bazel" for row in rows)
                or not any(row.role == "treatment" for row in rows)
                or not any(row.role != "treatment" for row in rows)):
            raise Refusal("UNMAPPED", f"Included check {name} needs runnable treatment and controls")
        maps[name] = rows
    return maps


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


def go_cases(log, *, incomplete=None):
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
                if GO_DIAGNOSTIC.match(message[0]) or (
                    GO_EMPTY_DIAGNOSTIC.match(message[0]) and any(part.strip() for part in message[1:])
                ):
                    assertions[current].append("\n".join(part.strip() for part in message))
    if incomplete is not None:
        incomplete.update(name for name in ran.keys() | ends.keys()
                          if ran.get(name, 0) != 1 or len(ends.get(name, ())) != 1)
    cases = {}
    for name, outcomes in ends.items():
        if ran[name] != 1 or len(outcomes) != 1:
            continue
        cases[name] = (outcomes[0], tuple(assertions[name]))
    return cases, package_end


def bun_failure_details(failure):
    body = "".join(failure.itertext())
    text = body if body.strip() else failure.get("message", "")
    text = BUN_STACK.split(text, maxsplit=1)[0].rstrip()
    if CRASH.search(text):
        return (), True
    if failure.get("type") == "AssertionError" or BUN_MATCHER_HEADER.match(text.lstrip()):
        return (text,), False
    return (), False


def xml_cases(xml):
    if not xml:
        return {}, False, None, set()
    root = ElementTree.fromstring(xml)
    results = defaultdict(list)
    crashed = False
    first_failed = None

    def collect(node, suites):
        nonlocal crashed, first_failed
        if node.tag == "testsuite" and node.get("name"):
            suites = [*suites, node.get("name")]
        if node.tag != "testcase":
            for child in node:
                collect(child, suites)
            return
        name = node.get("name", "")
        failure = node.find("failure")
        if node.find("error") is not None:
            crashed = True
            result = ("fail", ())
        elif failure is not None:
            messages, crash = bun_failure_details(failure)
            crashed |= crash
            result = ("fail", messages)
        elif node.find("skipped") is not None or node.get("status") in {"notrun", "skipped", "disabled"}:
            result = ("skip", ())
        else:
            result = ("pass", ())
        full_name = " > ".join([*suites, name])
        if first_failed is None and result[0] == "fail":
            first_failed = full_name
        results[full_name].append(result)

    collect(root, [])
    ambiguous = {name for name, items in results.items() if len(items) > 1}
    return {name: items[0] for name, items in results.items() if name not in ambiguous}, crashed, first_failed, ambiguous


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
    unexpected_attempt: bool = False
    ambiguous_cases: set = field(default_factory=set)
    bun: bool = False
    incomplete_go_log: bool = False
    incomplete_cases: set = field(default_factory=set)

    @property
    def cached(self):
        return any(self.cached_locally) or any(self.cached_remotely)


def diagnostic_case_name(name):
    name = redact_output(name)
    if len(name) > CASE_NAME_LIMIT:
        return name[:CASE_NAME_LIMIT - 1] + "…"
    return name


def read_attempts(events, target, go, code):
    observed = TestRun(code, [], {}, False, False, None, bun=not go)
    cases = defaultdict(list)
    summaries = []
    if not events.is_file():
        return observed
    with events.open(encoding="utf-8") as stream:
        for line in stream:
            event = json.loads(line)
            event_id = event.get("id", {})
            if "buildFinished" in event_id:
                observed.complete = event.get("finished", {}).get("exitCode", {}).get("code", 0) == code
            if event_id.get("testSummary", {}).get("label") == target:
                summary = event.get("testSummary", {})
                summaries.append(summary)
                if summary.get("runCount", 1) != 1 or summary.get("attemptCount", 1) != 1:
                    observed.unexpected_attempt = True
            attempt = event_id.get("testResult", {})
            if attempt.get("label") != target:
                continue
            if attempt.get("run") != 1 or attempt.get("attempt") != 1:
                observed.unexpected_attempt = True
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
                reported, terminal = go_cases(log, incomplete=observed.incomplete_cases)
                observed.incomplete_go_log |= terminal is None
                if terminal == "PASS" and not observed.crash and GO_FILTER_REJECTION.search(log):
                    observed.filter_rejected = True
                required = {"PASSED": "PASS", "FAILED": "FAIL"}.get(observed.statuses[-1])
                if required is not None and terminal != required and reported:
                    observed.crash = True
            else:
                reported, crashed, first_failed, ambiguous = xml_cases(reports.get("test.xml"))
                observed.ambiguous_cases.update(ambiguous)
                observed.crash |= crashed
                if observed.statuses[-1] == "FAILED" and first_failed and not observed.diagnostic:
                    observed.diagnostic = f"Bun case failed: {diagnostic_case_name(first_failed)}"
            for name, finding in reported.items():
                cases[name].append(finding)
    if observed.statuses:
        overall = "FAILED" if "FAILED" in observed.statuses else "PASSED"
        observed.complete &= (
            len(summaries) == 1
            and set(observed.statuses) <= {"PASSED", "FAILED"}
            and summaries[0].get("overallStatus") == overall
            and summaries[0].get("runCount") == summaries[0].get("attemptCount") == 1
            and summaries[0].get("totalRunCount") == len(observed.statuses)
        )
    if observed.cached:
        cases, observed.diagnostic = {}, None
    if not go:
        observed.ambiguous_cases.update(name for name, items in cases.items() if len(items) > 1)
    observed.cases = {name: items[0] for name, items in cases.items() if len(items) == 1}
    return observed


def tool_version(tool):
    try:
        command = ["go", "version"] if tool == "go" else [tool, "--version"]
        return subprocess.check_output(command, stderr=subprocess.DEVNULL, text=True).strip()
    except (OSError, subprocess.CalledProcessError):
        return None


def bazel_test(targets, directory, commands, test_flags):
    events = directory / "events.json"
    events.unlink(missing_ok=True)
    startup = shlex.split(os.environ.get("CHECK_PROOFS_BAZEL_STARTUP", ""))
    flags = shlex.split(os.environ.get("CHECK_PROOFS_BAZEL_FLAGS", ""))
    command = ["bazel", *startup, "test", *targets, "--config=ci", "--nocache_test_results", "--flaky_test_attempts=1",
               "--runs_per_test=1", "--remote_download_minimal", "--build_event_json_file_path_conversion=false",
               *flags, f"--build_event_json_file={events}", *test_flags]
    started = time.monotonic()
    run = subprocess.run(command, stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT)
    receipt = {"argv": command, "exit": run.returncode, "seconds": round(time.monotonic() - started, 3)}
    commands.append(receipt)
    return events, receipt


def run_bazel(row, directory, commands, test_flags=None):
    flags = row.flags if test_flags is None else test_flags
    events, receipt = bazel_test([row.target], directory, commands, flags)
    code = receipt["exit"]
    try:
        observed = read_attempts(events, row.target, row.go, code)
    except (OSError, ValueError, ElementTree.ParseError) as error:
        receipt["report_error"] = type(error).__name__
        observed = TestRun(code, [], {}, True, False, None)
    receipt.update(statuses=observed.statuses, cached_locally=observed.cached_locally,
                   cached_remotely=observed.cached_remotely)
    if code and observed.diagnostic and not observed.cached:
        receipt["diagnostic"] = observed.diagnostic
    return observed


def required_cases_targets(targets, report):
    if not targets:
        return set()
    startup = shlex.split(os.environ.get("CHECK_PROOFS_BAZEL_STARTUP", ""))
    labels = " ".join(sorted(targets))
    expression = (f'let checked = attr(args, "--check", set({labels})) in '
                  '$checked union kind("^required_cases_check rule$", labels(data, $checked))')
    argv = ["bazel", *startup, "query", "--keep_going", "--output=xml", expression]
    query = subprocess.run(argv, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
    receipt = {"argv": argv, "exit": query.returncode, "targets": []}
    report.setdefault("required_cases_queries", []).append(receipt)
    try:
        rules = ElementTree.fromstring(query.stdout).findall("rule")
    except ElementTree.ParseError:
        return set()
    checks = {rule.get("name") for rule in rules if rule.get("class") == "required_cases_check"}
    guarded = set()
    for rule in rules:
        target = rule.get("name")
        if target not in targets:
            continue
        args = [arg.get("value", "") for arg in rule.findall("list[@name='args']/string")]
        for flag, argument in zip(args, args[1:]):
            if flag != "--check" or not argument.startswith("$(rootpath ") or not argument.endswith(")"):
                continue
            check = argument[len("$(rootpath "):-1]
            if not check.startswith(("//", "@")):
                check = f"{target.split(':', 1)[0]}:{check.removeprefix(':')}"
            if check in checks:
                guarded.add(target)
    receipt["targets"] = sorted(guarded)
    return guarded


def run_baseline(row, directory, report, flags, names, results):
    key = (row.target, flags)
    whole_key = (row.target, GO_WHOLE_TARGET)
    if row.go and whole_key in results:
        return results[whole_key]
    if key in results:
        return results[key]

    commands = report["commands"]
    observed = run_bazel(row, directory, commands, flags)
    assert_clean(report["head"])
    if flags == GO_WHOLE_TARGET:
        commands[-1]["baseline_scope"] = "whole_target"
    if (row.go and flags and flags != GO_WHOLE_TARGET and observed.filter_rejected and observed.complete and observed.code == 3
            and not observed.unexpected_attempt and set(observed.statuses) == {"FAILED"}
            and all(case_end(observed, name) == "pass" for name in names)):
        commands[-1]["filter_rejected"] = True
        observed = run_bazel(row, directory, commands, GO_WHOLE_TARGET)
        assert_clean(report["head"])
        commands[-1]["baseline_scope"] = "whole_target"
        key = whole_key
    results[key] = observed
    return observed


def shard_family(row):
    if row.go and (match := GO_SHARD.fullmatch(row.target)):
        return match[1]
    return None


def find_shard_baselines(family, names, known, directory, report):
    package = family.rsplit(":", 1)[0]
    startup = shlex.split(os.environ.get("CHECK_PROOFS_BAZEL_STARTUP", ""))
    argv = ["bazel", *startup, "query", f'filter("^{re.escape(family)}_shard_[0-9]+$", {package}:*)']
    queried = subprocess.run(argv, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
    commands = report["commands"]
    commands.append({"kind": "shard_query", "argv": argv, "exit": queried.returncode})
    if queried.returncode:
        raise Refusal("SHARD_LOOKUP_FAILED", f"{family}: Bazel query exited {queried.returncode}")
    siblings = sorted({label for label in queried.stdout.splitlines()
                       if LABEL.fullmatch(label) and (match := GO_SHARD.fullmatch(label)) and match[1] == family})
    remaining = [target for target in siblings if target not in known]
    whole = dict(known)
    if remaining:
        events, receipt = bazel_test(remaining, directory, commands, ("--keep_going", *GO_WHOLE_TARGET))
        receipt.update(kind="shard_baselines", cases=sorted(names), shards={})
        code = receipt["exit"]
        for target in remaining:
            try:
                result = read_attempts(events, target, True, code)
            except (OSError, ValueError) as error:
                raise Refusal("SHARD_LOOKUP_FAILED", f"{target}: unreadable whole-shard report") from error
            statuses = set(result.statuses)
            receipt["shards"][target] = {"cases": sorted(names & result.cases.keys()), "statuses": result.statuses,
                                        "cached_locally": result.cached_locally, "cached_remotely": result.cached_remotely}
            if code not in {0, 3}:
                raise Refusal("SHARD_LOOKUP_FAILED", f"{family}: whole-shard Bazel command exited {code}")
            result.code = 3 if "FAILED" in statuses else 0
            whole[target] = result
        if bool(code) != any(whole[target].code for target in remaining):
            raise Refusal("SHARD_LOOKUP_FAILED", f"{family}: whole-shard results disagree with the Bazel exit code")
    found = defaultdict(list)
    for target in siblings:
        result = whole[target]
        statuses = set(result.statuses)
        if (not result.complete or result.cached or result.unexpected_attempt or result.incomplete_go_log or result.crash
                or result.code not in {0, 3} or not statuses or statuses - {"PASSED", "FAILED"}):
            raise Refusal("SHARD_LOOKUP_FAILED", f"{target}: no complete uncached first-attempt whole-shard result")
        if incomplete := sorted(names & result.incomplete_cases):
            raise Refusal("SHARD_LOOKUP_FAILED", f"{target}: incomplete Go case results for {', '.join(incomplete)}")
        for name in names & result.cases.keys():
            found[name].append(target)
    assert_clean(report["head"])
    for name, targets in sorted(found.items()):
        if len(targets) != 1:
            raise Refusal("AMBIGUOUS_CASE", f"{name} appeared in multiple Go shards: {', '.join(targets)}")
    return {name: (targets[0], whole[targets[0]]) for name, targets in found.items()}


def baseline_groups(requests, directory, report):
    initial, missing, measured, results = [], defaultdict(set), defaultdict(dict), {}
    guarded = required_cases_targets({row.target for row, _, _ in requests if row.go and not shard_family(row)}, report)
    for row, names, flags in requests:
        family = shard_family(row)
        result = run_baseline(row, directory, report, GO_WHOLE_TARGET if family or row.target in guarded else flags,
                              names, results)
        initial.append((row, names, result))
        if family:
            measured[family][row.target] = result
            if expected_cases(result, names, control=False) == "ABSENT":
                missing[family].update(name for name in names if case_end(result, name) == "absent")
    routing = {family: find_shard_baselines(family, names, measured[family], directory, report)
               for family, names in sorted(missing.items())}
    answer = []
    for row, names, result in initial:
        relocated = routing.get(shard_family(row), {})
        groups = defaultdict(list)
        observed = {row.target: result}
        for name in names:
            target = row.target
            if name in relocated and case_end(result, name) == "absent":
                target, observed_result = relocated[name]
                observed[target] = observed_result
            groups[target].append(name)
        answer.append([(target, selected, observed[target]) for target, selected in groups.items()])
    return answer


def expected_cases(observed, names, control, expect=None, *, matches=None):
    if observed.unexpected_attempt:
        return "UNEXPECTED_ATTEMPT"
    if observed.cached:
        return "CACHED_RESULT"
    if control and not observed.statuses and observed.code == 1:
        return "CONTROL_NO_COMPILE"
    if control and (observed.crash or not observed.complete or observed.code not in {0, 3}
                    or any(status not in {"PASSED", "FAILED"} for status in observed.statuses)):
        return "CONTROL_CRASH"
    if observed.ambiguous_cases.intersection(names):
        return "AMBIGUOUS_CASE"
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
    if expect is not None:
        if observed.bun:
            expect = re.compile(expect.pattern, expect.flags | re.MULTILINE)
        spans = [expect_match(observed.cases[name][1], expect) for name in names]
        if any(span is None for span in spans):
            return "CONTROL_WRONG_FAILURE"
        if matches is not None:
            matches.extend(spans)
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


def expect_match(messages, expect):
    for message in messages:
        if found := expect.search(message):
            return found.group()
    return None


def case_end(observed, name):
    return "cached" if observed.cached else observed.cases.get(name, ("absent", None))[0]


def apply_fault(row, patch_root, head, fault, execute):
    path = (patch_root / row.patch).resolve()
    if not path.is_relative_to(patch_root) or not path.is_file():
        raise Refusal("CONTROL_NOT_APPLIED", f"Patch {row.patch!r} is outside the map checkout or missing")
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
        raise Refusal("CONTROL_NOT_APPLIED", f"Patch {row.patch!r} did not apply (git exited {result.returncode})")
    try:
        if not git("diff", "--cached", "--name-only").stdout:
            raise Refusal("CONTROL_NOT_APPLIED", f"Patch {row.patch!r} made no change")
        fault["applied"] = True
        return execute(expect)
    finally:
        result = git("apply", "--index", "--reverse", "-", input_text=patch, check=False)
        if result.returncode:
            raise Refusal("CONTROL_NOT_APPLIED", f"Could not reverse patch {row.patch!r} (git exited {result.returncode})")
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


def validate_included_results(maps, results, head):
    if maps.keys() != results.keys():
        different = ", ".join(sorted(maps.keys() ^ results.keys()))
        raise Refusal("INCOMPLETE_PROCEDURE", f"Missing or unexpected included procedure: {different}")
    for check, rows in maps.items():
        result = results[check]
        if result["head"] != head or result["sha256"] != rows[0].check_sha256:
            raise Refusal("MIXED_PROCEDURE", f"Included check {check} has a different head or definition")
        expected = Counter((row.role, row.fault_id, row.target, phase, name, "fail" if phase == "fault" else "pass")
                           for row, phase, names in case_plan(rows) for name in names)
        actual = Counter(tuple(case[key] for key in ("role", "fault_id", "target", "phase", "case", "end"))
                         for case in result["cases"])
        if result["rows"] != len(rows) or actual != expected:
            raise Refusal("INCOMPLETE_PROCEDURE", f"Included check {check} has missing or unexpected case results")
        expected_faults = {(row.role, row.fault_id, row.patch or None) for row in rows if row.role != "treatment"}
        faults = result["faults"]
        if (len(faults) != len(expected_faults)
                or {(fault["kind"], fault["id"], fault["patch"]) for fault in faults} != expected_faults
                or any(not fault["applied"] or (fault["kind"] == "control" and not fault["first_failing_line"])
                       for fault in faults)):
            raise Refusal("INCOMPLETE_PROCEDURE", f"Included check {check} has missing or incomplete fault results")


def run_rows(rows, report, patch_root, temporary, probe, issues):
    treatments = [row for row in rows if row.role == "treatment"]
    controls = [row for row in rows if row.role != "treatment"]
    if probe:
        rows = [row for row in treatments if row.runner == "bazel"]
    case_slots = defaultdict(list)
    plan = list(case_plan(rows))
    for row, phase, names in plan:
        for name in names:
            case = {"role": row.role, "fault_id": row.fault_id, "target": row.target,
                    "mapped_target": row.target, "used_target": row.target, "phase": phase, "case": name, "end": "absent"}
            report["cases"].append(case)
            case_slots[(row, phase)].append(case)
    faults = defaultdict(list)
    for row in rows:
        if row.role != "treatment":
            faults[(row.role, row.fault_id, row.patch)].append(row)
    fault_reports = {key: {"kind": key[0], "id": key[1], "patch": key[2] or None,
                           "applied": False, "first_failing_line": None} for key in faults}
    report["faults"] = list(fault_reports.values())
    if not treatments:
        raise Refusal("UNMAPPED", "The map has no treatment")
    if not probe and any(row.runner != "bazel" for row in rows):
        raise Refusal("NOT_RUNNABLE_HERE", "This proof needs a runner other than Bazel")
    if not probe and not controls:
        raise Refusal("CONTROLS_MISSING", "The map has no control")

    def execute(row, target, names, results):
        flags = go_filter(names) if row.go else ()
        key = (target, flags)
        if key not in results:
            results[key] = run_bazel(replace(row, target=target), temporary, report["commands"], flags)
        return results[key]

    def record(row, target, phase, names, observation, expect=None, *, matches=None):
        reason = expected_cases(observation, names, phase == "fault", expect, matches=matches)
        for case in case_slots[(row, phase)]:
            if case["case"] in names:
                case.update(used_target=target, end=case_end(observation, case["case"]))
        if reason:
            detail = f"{target} {' '.join(names)} ({phase})"
            if reason == "TARGET_RED":
                detail += f": {observation.diagnostic or 'Bazel exited ' + str(observation.code)}"
            elif reason == "CONTROL_NO_OWN_FAILURE":
                detail += f": {redact_output(no_own_failure_detail(observation, names, row.go))}"
            elif reason == "AMBIGUOUS_CASE":
                detail += ": ambiguous Bun case. Use a suite-qualified case name."
            elif reason == "UNEXPECTED_ATTEMPT":
                detail += ": expected Bazel run 1, attempt 1"
            elif reason == "ABSENT" and observation.bun:
                missing = set(names) - observation.cases.keys()
                qualified = sorted({case for case in observation.cases.keys() | observation.ambiguous_cases
                                    if any(case.endswith(f" > {name}") for name in missing)})
                if qualified:
                    detail += ": use the full Bun case name. Found " + ", ".join(map(diagnostic_case_name, qualified))
            elif reason == "ABSENT" and row.go and row.test in observation.cases:
                missing = [name for name in names if name != row.test and case_end(observation, name) == "absent"]
                if missing:
                    detail = f"{target} ({phase}): {', '.join(missing)}: no such subtest; is there a comma in its name?"
            issues.append((reason, detail))
        return reason

    requests = [(row, names, row.flags) for row, phase, names in plan if phase == "baseline"]
    resolved = {}
    for (row, _, _), groups in zip(requests, baseline_groups(requests, temporary, report), strict=True):
        reasons = []
        for target, names, observed in groups:
            for name in names:
                resolved[(row.target, name)] = target
            reasons.append(record(row, target, "baseline", names, observed))
        if row.role == "control_case" and not any(reasons):
            fault_reports[(row.role, row.fault_id, row.patch)]["applied"] = True
    for key, group in faults.items():
        kind, _, _ = key
        if kind != "control":
            continue
        fault = fault_reports[key]

        def replay(expect):
            replays = {}
            for row in group:
                groups = defaultdict(list)
                for name in row.control_names:
                    groups[resolved.get((row.target, name), row.target)].append(name)
                for target, names in groups.items():
                    observed = execute(row, target, names, replays)
                    matches = []
                    record(row, target, "fault", names, observed, expect, matches=matches)
                    if matches and fault["first_failing_line"] is None:
                        fault["first_failing_line"] = matches[0]

        try:
            apply_fault(group[0], patch_root, report["head"], fault, replay)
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
    if not values:
        return text
    pattern = re.compile("|".join(re.escape(value) for value in sorted(values, key=len, reverse=True)))

    def redact(value):
        if isinstance(value, str):
            return pattern.sub("[redacted]", value)
        if isinstance(value, dict):
            return {key: redact(item) for key, item in value.items()}
        if isinstance(value, (list, tuple)):
            return [redact(item) for item in value]
        return value

    return redact(text)


def save_report(args, report, *, rows_only):
    output = args.out.resolve()
    output.mkdir(parents=True, exist_ok=True)
    (output / f"{args.check}.json").write_text(json.dumps(redact_output(report), indent=2) + "\n", encoding="utf-8")
    provenance = f"Driver `{report['driver_head']}`."
    if report["driver_changed_in_pr"] is not None:
        provenance += " Pull request changes proof files." if report["driver_changed_in_pr"] else " Pull request leaves proof files unchanged."
    lines = [report["outcome"], provenance, "", f"`{args.check}` at `{report['head']}`"]
    if rows_only:
        lines[:0] = ["rows only: this job proves no whole check", ""]
    if report["reason"]:
        lines.extend(["", f"**{report['reason']}**", "", report["detail"]])
    lines.extend(["", f"{len(report['cases'])} case results across {len(report['commands'])} Bazel calls."])
    if any(command.get("baseline_scope") == "whole_target" for command in report["commands"]):
        lines.extend(["", "Used unfiltered Go baselines where the target required them."])
    for check, result in report.get("included_checks", {}).items():
        lines.extend(["", f"Included `{check}` at `{result['head']}` with {result['rows']} mapped rows "
                      f"and definition `{result['sha256']}`."])
    moved = sorted({(case["mapped_target"], case["used_target"]) for case in report["cases"]
                    if case["mapped_target"] != case["used_target"]})
    for mapped, used in moved:
        lines.extend(["", f"Found cases mapped to `{mapped}` in `{used}`."])
    for fault in report["faults"]:
        lines.extend(["", f"- `{fault['id']}` {'applied' if fault['applied'] else 'did not apply'}"])
        if span := fault["first_failing_line"]:
            lines.extend(["", *("      " + part for part in span.split("\n"))])
    summary = redact_output("\n".join(lines)) + "\n"
    (output / f"{args.check}.md").write_text(summary, encoding="utf-8")
    if destination := os.environ.get("GITHUB_STEP_SUMMARY"):
        with Path(destination).open("a", encoding="utf-8") as stream:
            stream.write(summary + "\n")


def run(args):
    marker = proof_marker(args.map, args.check)
    started = time.monotonic()
    report = {"check_id": args.check, "sha256": None, "repo": os.environ.get("GITHUB_REPOSITORY"),
              "pull_request": os.environ.get("CHECK_PROOFS_PULL_REQUEST") or None,
              "head": None, "tree": None, "driver_head": os.environ.get("CHECK_PROOFS_DRIVER_HEAD"),
              "driver_changed_in_pr": {"true": True, "false": False}.get(os.environ.get("CHECK_PROOFS_DRIVER_CHANGED")),
              "map_head": os.environ.get("CHECK_PROOFS_MAP_HEAD"),
              "event": os.environ.get("GITHUB_EVENT_NAME"), "event_head": os.environ.get("GITHUB_SHA"),
              "run_id": os.environ.get("GITHUB_RUN_ID"), "job": os.environ.get("CHECK_PROOFS_JOB_NAME", os.environ.get("GITHUB_JOB")),
              "attempt": os.environ.get("GITHUB_RUN_ATTEMPT"), "mode": "treatment_only" if args.treatment_only else "proof",
              "counts": marker == "complete" and not args.treatment_only,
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
        included = {}
        if not args.treatment_only:
            included = read_included_maps(directory, args.check, read_inclusions(directory))
        report["sha256"] = rows[0].check_sha256
        report["bazel_version"] = tool_version("bazel")
        report["go_version"] = tool_version("go")
        with tempfile.TemporaryDirectory(prefix="check-proofs-") as work:
            run_rows(rows, report, patch_root, Path(work), args.treatment_only, issues)
            if included:
                results = report["included_checks"] = {}
                for check, procedure in included.items():
                    child = {"head": git("rev-parse", "HEAD").stdout.strip(), "sha256": procedure[0].check_sha256,
                             "rows": len(procedure), "commands": report["commands"], "cases": [], "faults": []}
                    child_issues = []
                    try:
                        run_rows(procedure, child, patch_root, Path(work), False, child_issues)
                    finally:
                        child.pop("commands")
                        results[check] = child
                    issues.extend((reason, f"{check}: {detail}") for reason, detail in child_issues)
                if not issues:
                    validate_included_results(included, results, report["head"])
        assert_clean(report["head"])
    except Refusal as error:
        issues.append((error.reason, str(error)))
    except (OSError, ValueError, TypeError, csv.Error, ElementTree.ParseError, subprocess.CalledProcessError) as error:
        issues.append(("UNMAPPED", str(error)))
    reason, detail = next((issue for issue in issues if issue[0] in ABSENCE), issues[0] if issues else (None, None))
    report.update(reason=reason, detail=detail, issues=[{"reason": r, "detail": d} for r, d in issues],
                  outcome="absent" if reason in ABSENCE else "failed" if reason else "passed",
                  seconds=round(time.monotonic() - started, 3))
    save_report(args, report, rows_only=marker == "rows")
    if reason:
        print(redact_output(f"{reason}: {detail}"), file=sys.stderr)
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
    families = {key: shard_family(items[0][1]) or key[0] for key, items in groups.items()}
    selected = set(sorted(set(families.values()))[args.part - 1::args.parts])
    batches = [groups[key] for key in sorted(groups) if families[key] in selected]
    requests = []
    for items in batches:
        rows = [row for _, row in items]
        names = sorted({name for row in rows if row.go for name in (row.names[1:] or [row.test])})
        requested = sorted({name for row in rows for name in row.names})
        requests.append((rows[0], requested, go_filter(names) if names else ()))
    with tempfile.TemporaryDirectory(prefix="check-proofs-") as work:
        observed = baseline_groups(requests, Path(work), report)
        for items, results in zip(batches, observed, strict=True):
            cases = {}
            for target, names, result in results:
                reason = expected_cases(result, names, control=False)
                failed_targets += bool(reason)
                if reason in {"CACHED_RESULT", "TARGET_RED"}:
                    report["red_targets"].append({"target": target, "reason": reason, "first_failing_line": result.diagnostic})
                cases.update({name: (target, case_end(result, name)) for name in names})
            for check, row in items:
                for name in row.names:
                    target, end = cases[name]
                    report["cases"].append({"check_id": check, "target": row.target, "mapped_target": row.target,
                                            "used_target": target, "case": name, "end": end})
            artifact.write_text(json.dumps(redact_output(report), indent=2) + "\n", encoding="utf-8")
    counts = {end: sum(case["end"] == end for case in report["cases"]) for end in ("pass", "fail", "skip", "absent", "cached")}
    outcome = ("absent" if counts["absent"] or counts["skip"] or counts["cached"]
               else "failed" if failed_targets or counts["fail"] else "passed")
    report.update(outcome=outcome, counts=counts, seconds=round(time.monotonic() - started, 3))
    artifact.write_text(json.dumps(redact_output(report), indent=2) + "\n", encoding="utf-8")
    summary = f"{outcome}\n\n{len(report['commands'])} Bazel calls, {counts}, {report['seconds']:.3f}s\n"
    (output / f"unfinished-{args.part}.md").write_text(summary, encoding="utf-8")
    if destination := os.environ.get("GITHUB_STEP_SUMMARY"):
        Path(destination).write_text(summary, encoding="utf-8")
    print(summary)
    return int(outcome != "passed")


def branch_checks(path, branch):
    if not path.is_file():
        return []
    rows = {}
    with path.open(newline="", encoding="utf-8") as stream:
        for name, checks in csv.reader(stream, delimiter="\t"):
            rows.setdefault(name, checks)
    return split_list(rows.get(branch, rows.get("*", "")))


def proof_marker(directory, check):
    check_name(check)
    complete = (directory / f"{check}.complete").is_file()
    rows = (directory / f"{check}.rows").is_file()
    if complete and rows:
        raise Refusal("UNMAPPED", f"{check} has both .complete and .rows markers")
    return "complete" if complete else "rows" if rows else None


def plan(args):
    files = sorted(path for path in args.map.glob("*") if path.is_file())
    inventory = [file.stem for file in files if file.suffix == ".tsv" and file.name not in {"branches.tsv", INCLUDES}]
    included = read_inclusions(args.map)
    markers = {name: proof_marker(args.map, name) for name in inventory}
    for file in files:
        if file.suffix == ".tsv":
            continue
        if file.suffix not in {".complete", ".rows"}:
            raise Refusal("UNMAPPED", f"Unknown map file ending: {file.name}")
        if file.stem not in markers:
            raise Refusal("UNMAPPED", f"Marker {file.name} has no matching TSV")
    if args.event == "pull_request":
        wanted = ["*"] if args.branch == "infra-3570/check-proofs" else branch_checks(args.map / "branches.tsv", args.branch)
    elif args.event == "workflow_dispatch":
        wanted = split_list(args.checks)
    else:
        wanted = ["*"]
    selected = inventory if wanted == ["*"] else sorted(set(wanted))
    matrix, notes = [], []
    prefix = f"{args.name_prefix}: " if args.name_prefix else ""
    for check in selected:
        marker = markers.get(check)
        if marker is None:
            notes.append((check, "no .complete or .rows marker"))
            continue
        try:
            rows = read_map(args.map, check)
            read_included_maps(args.map, check, included)
            if not any(row.role == "treatment" for row in rows):
                notes.append((check, "no treatment"))
            elif any(row.runner != "bazel" for row in rows):
                reasons = sorted({row.target for row in rows if row.runner == "none" and row.target})
                notes.append((check, "unavailable runner" + (f" ({reasons[0]})" if reasons else "")))
            elif not any(row.role != "treatment" for row in rows):
                notes.append((check, "no controls"))
            else:
                counts = marker == "complete"
                name = f"{prefix}infra-3570/{check}" if counts else f"rows of {check}"
                matrix.append({"check": check, "name": name, "counts": counts})
        except (Refusal, csv.Error, UnicodeError, TypeError) as error:
            notes.append((check, str(error)))
    if len(matrix) > 256:
        raise Refusal("UNMAPPED", "The check plan exceeds GitHub Actions' 256-leg matrix limit")
    for check, note in notes:
        print(f"{check}: {note}", file=sys.stderr)
    if summary := os.environ.get("GITHUB_STEP_SUMMARY"):
        complete = sum(job["counts"] for job in matrix)
        Path(summary).write_text("### Check proofs\n\n" + f"{complete} complete checks, {len(matrix) - complete} rows-only jobs.\n\n"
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
    planner = commands.add_parser("plan")
    planner.add_argument("--map", type=Path, required=True)
    planner.add_argument("--event", choices=["push", "pull_request", "workflow_dispatch"], required=True)
    planner.add_argument("--branch", default="")
    planner.add_argument("--checks", default="")
    planner.add_argument("--name-prefix", choices=["", "manual", "trial"], default="")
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
