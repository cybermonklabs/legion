"""Readers of the artefacts a test run leaves, each naming what it could not read.

Every reader raises `Incomplete` where it enumerated nothing rather than returning an
empty answer that reads as a clean one: an empty `-test.list`, a report with no case, a
declared-skip list with no row. The build and observe steps turn that into UNKNOWN.
"""

import json
import re
import xml.etree.ElementTree as ElementTree

MANGLE = re.compile(r"[^A-Za-z0-9._-]")
ENV_TOKEN = re.compile(r"[A-Z][A-Z0-9_]+")
CASE_FAIL = ("failure", "error")
ROLES = ("reference", "under-test", "decision", "control")
# The options of a run that decide which tests it ran, how many times, and what wraps them. A
# whole command line can carry a credential, so the reader keeps these and drops the rest.
TEST_OPTIONS = ("--test_arg", "--test_filter", "--test_env", "--run_under",
                "--cache_test_results", "--runs_per_test", "--flaky_test_attempts")


class Incomplete(Exception):
    """A reader enumerated nothing; the message names the artefact it could not read."""


def mangle(label):
    """The on-disk name of a label: each character outside [A-Za-z0-9._-] becomes `_`."""
    return MANGLE.sub("_", label)


def read_list(path):
    """The names a rules_go `-test.list` file holds, one a line. UNKNOWN for an empty file."""
    with open(path) as handle:
        names = [line.strip() for line in handle if line.strip()]
    if not names:
        raise Incomplete(f"{path}: the -test.list file names no test")
    return names


def _tree(path):
    try:
        return ElementTree.parse(path).getroot()
    except (OSError, ElementTree.ParseError) as error:
        raise Incomplete(f"{path}: cannot read the test report: {error}") from error


def _go_results(root, path):
    if root.tag != "testsuites":
        raise Incomplete(f"{path}: is not a rules_go testsuites report")
    results = []
    for case in root.iter("testcase"):
        name = case.get("name")
        if not name:
            raise Incomplete(f"{path}: holds an unnamed testcase")
        if any(case.find(tag) is not None for tag in CASE_FAIL):
            result = "fail"
        elif case.find("skipped") is not None:
            result = "skip"
        else:
            result = "pass"
        results.append((name, result))
    if not results:
        raise Incomplete(f"{path}: the report holds no testcase")
    return results


def read_go_report(path):
    """The rules_go testsuites report as (name, result) pairs in document order, each result
    `pass`, `fail` or `skip`. Duplicates are kept so the caller can find a double result."""
    return _go_results(_tree(path), path)


def bun_case_id(parts):
    """The case identity bazel/casecap/check.go writes: the JSON array compacted, keeping
    non-ASCII runes as themselves."""
    return json.dumps(parts, separators=(",", ":"), ensure_ascii=False)


def _bun_results(root, path, directory):
    if root.tag != "testsuites" or root.get("name") != "bun test":
        raise Incomplete(f"{path}: is not a bun test JUnit report")
    results = []

    def visit(suite, parents):
        for case in suite.findall("testcase"):
            name = case.get("name")
            if name is None:
                raise Incomplete(f"{path}: a Bun case has no name")
            line = case.get("line", "")
            skipped = case.find("skipped") is not None
            failed = any(case.find(tag) is not None for tag in CASE_FAIL)
            if line == "" and name == "(unnamed)" and skipped and not failed:
                continue
            case_file = case.get("file", "")
            joined = f"{directory}/{case_file}" if directory else case_file
            parts = [joined, *parents, name]
            result = "fail" if failed else "skip" if skipped else "pass"
            results.append((bun_case_id(parts), result))
        for child in suite.findall("testsuite"):
            child_name = child.get("name")
            if child_name is None:
                raise Incomplete(f"{path}: a Bun describe has no name")
            visit(child, [*parents, child_name])

    for suite in root.findall("testsuite"):
        visit(suite, [])
    if not results:
        raise Incomplete(f"{path}: the Bun report holds no case")
    return results


def read_bun_report(path, directory):
    """The Bun JUnit report as (case identity, result) pairs. The identity is the file path
    joined to the runner's directory, each enclosing describe, then the case name, following
    `readBun`. Bun's unnamed skipped suite hook (line-less, named "(unnamed)") is left out."""
    return _bun_results(_tree(path), path, directory)


def read_report(path, directory=None):
    """A test report, read as a Bun JUnit report where it is one, else as a rules_go report.

    A Bun case's identity holds the path of its file in the repository, which is the runner's
    own directory joined to the path Bun reports. A reader given no directory for a Bun report
    is UNKNOWN rather than making an identity of the report alone, since that identity names no
    case of the inventory."""
    root = _tree(path)
    if root.tag == "testsuites" and root.get("name") == "bun test":
        if directory is None:
            raise Incomplete(f"{path}: a Bun report whose runner's directory nothing names")
        return _bun_results(root, path, directory)
    return _go_results(root, path)


def _normalise_label(label):
    label = label.removeprefix("@@")
    label = label.removeprefix("@")
    return label


def _kept_option(word):
    """The option as the observations record it. The value of a `--test_env` is dropped: the
    variable's name decides which tests run, and its value is where a credential would sit."""
    flag, _, value = word.partition("=")
    if flag == "--test_env" and "=" in value:
        return f"{flag}={value.split('=', 1)[0]}"
    return word


def read_bep(path):
    """The build event file: its invocation id, commit, the test options its own events record,
    each test result (label, run, shard, attempt, status, whether it was a cache hit and its
    test.xml URI) and each test summary. The options are None where no event records them.

    `.github/scripts/ci-failed-targets.py` reads the same file; this follows its reading of the
    testResult and testSummary events and their identities."""
    invocation = commit = options = None
    results = []
    summaries = {}
    with open(path, "rb") as handle:
        for line in handle:
            if not line.strip():
                continue
            event = json.loads(line)
            if not isinstance(event, dict):
                continue
            ids = event.get("id")
            if not isinstance(ids, dict):
                continue
            if "started" in ids:
                invocation = event.get("started", {}).get("uuid") or invocation
            if "optionsParsed" in ids:
                # An event with an empty command line records nothing, which is as blind as no
                # event at all, so it leaves the options unread rather than reading as "none".
                line = event.get("optionsParsed", {}).get("cmdLine", ())
                options = [_kept_option(word) for word in line
                           if word.split("=", 1)[0] in TEST_OPTIONS] if line else options
            if "buildMetadata" in ids:
                found = event.get("buildMetadata", {}).get("metadata", {}).get("COMMIT_SHA")
                commit = found or commit
            if "testSummary" in ids:
                label = _normalise_label(ids["testSummary"].get("label", ""))
                status = event.get("testSummary", {}).get("overallStatus")
                if label and status:
                    summaries[label] = status
            if "testResult" in ids:
                identity = ids["testResult"]
                label = _normalise_label(identity.get("label", ""))
                if not label:
                    continue
                payload = event.get("testResult", {})
                outputs = {
                    item.get("name"): item.get("uri")
                    for item in payload.get("testActionOutput", ())
                    if item.get("uri")
                }
                cached = bool(payload.get("cachedLocally")
                              or payload.get("executionInfo", {}).get("cachedRemotely"))
                results.append({
                    "label": label,
                    "run": int(identity.get("run", 1)),
                    "shard": int(identity.get("shard", 1)),
                    "attempt": int(identity.get("attempt", 1)),
                    "status": payload.get("status") or "NO_STATUS",
                    "cached": cached,
                    "xml_uri": outputs.get("test.xml"),
                })
    return {"invocation": invocation, "commit": commit, "options": options,
            "results": results, "summaries": summaries}


def env_tokens(prose):
    """Each environment-variable name in prose: a token of two or more upper-case letters,
    digits or underscores that carries an underscore or a digit, so a word of prose such as
    "CI" is left out. Values after `=` are dropped, and the order of first appearance is kept."""
    found = []
    for token in ENV_TOKEN.findall(prose):
        if "_" in token or any(character.isdigit() for character in token):
            if token not in found:
                found.append(token)
    return found


def read_declared_skips(path):
    """The rows of the EXPECTED_SKIPS list of a database-skips.sh. Each row is
    `<import path> <Test> <prose>`; the configuration is every environment variable the prose
    names and `runs_when` is the prose. UNKNOWN where the assignment is absent or holds no row."""
    with open(path) as handle:
        text = handle.read()
    match = re.search(r"EXPECTED_SKIPS='", text)
    if match is None:
        raise Incomplete(f"{path}: holds no EXPECTED_SKIPS assignment")
    start = match.end()
    try:
        end = text.index("'", start)
    except ValueError as error:
        raise Incomplete(f"{path}: the EXPECTED_SKIPS assignment is not closed") from error
    first_line = text.count("\n", 0, start) + 1
    rows = []
    for offset, line in enumerate(text[start:end].split("\n")):
        if not line.strip():
            continue
        parts = line.split(None, 2)
        if len(parts) < 3:
            raise Incomplete(f"{path}:{first_line + offset}: malformed EXPECTED_SKIPS row {line!r}")
        import_path, test, prose = parts
        rows.append({
            "import_path": import_path,
            "test": test,
            "runs_when": prose,
            "configuration": env_tokens(prose),
            "line": first_line + offset,
        })
    if not rows:
        raise Incomplete(f"{path}: EXPECTED_SKIPS holds no row")
    return rows


def _resolve_xml(uri):
    if uri is None:
        return None
    return uri[len("file://"):] if uri.startswith("file://") else uri


def _attempt_number(path):
    try:
        return int(path.stem.removeprefix("attempt_"))
    except ValueError:
        return 0


def _attempt_reports(directory):
    """The reports of the earlier attempts of one test action, which Bazel writes beside the
    last one as `test_attempts/attempt_<n>.xml`, in the order the attempts ran: `attempt_10`
    follows `attempt_2`, which the names alone do not say."""
    attempts = directory / "test_attempts"
    if not attempts.is_dir():
        return []
    found = [path for path in attempts.iterdir()
             if path.is_file() and path.name.startswith("attempt_") and path.suffix == ".xml"]
    return sorted(found, key=lambda path: (_attempt_number(path), path.name))


def report_paths(root, label):
    """Every report a run left for a target under a Bazel test-logs tree, in path order: the
    target's own `test.xml`, the report of each shard or repeated run Bazel split it into, and
    the `test_attempts/attempt_<n>.xml` of each attempt before the last. Where that tree holds
    none, the flat `<mangled label>.txt` a caller may stage instead."""
    package = label[2:].split(":")[0]
    name = label.split(":")[-1]
    base = root / package / name
    found = []
    if base.is_dir():
        direct = base / "test.xml"
        if direct.is_file():
            found.append(direct)
        found.extend(_attempt_reports(base))
        for child in sorted(base.iterdir()):
            if not child.is_dir():
                continue
            # A test.xml under `test_attempts` is no layout Bazel writes. It is read here so
            # that a reader refuses it by name, rather than passing over it without a word.
            shard = child / "test.xml"
            if shard.is_file():
                found.append(shard)
            found.extend(_attempt_reports(child))
    flat = root / f"{mangle(label)}.txt"
    if not found and flat.is_file():
        found.append(flat)
    return found


def _claimed_by(attempts, relative):
    """The test actions of the build event file whose `test.xml` is this report, matched by the
    path the run wrote it to: a report of one attempt is evidence of that attempt alone."""
    suffix = f"/{relative}"
    return [row for row in attempts if (row.get("xml_uri") or "").endswith(suffix)]


def _identity(row):
    return {"run": row["run"], "shard": row["shard"], "attempt": row["attempt"]}


def _name_attempt(identity):
    return "run {run} shard {shard} attempt {attempt}".format(**identity)


INVOCATION = "INVOCATION"


def _gathered_invocation(testlogs):
    """The run the gatherer says wrote the reports of this tree, or None where it says none."""
    if testlogs is None:
        return None
    path = testlogs / INVOCATION
    if not path.is_file():
        return None
    return path.read_text().strip() or None


def observe(bep_path, testlogs, run_id=None, bun_directories=None, commit=None,
            configuration=None, role=None):
    """The observations of one run: for each test target the build event file names, its overall
    status, whether its result was a cache hit, how many runs it had and the result of each test
    the reports of that target hold, each with the test action that reported it.

    A result names the attempt it came from so that a comparison can tell a retry from a second
    report of one attempt. The run names the commit it tested, the configuration it ran in and
    its role, which a later reader cannot derive: reference, under-test, decision or control.

    `bun_directories` binds a label to the directory its Bun runner runs in, as the plan gives
    it. A Bun report of a label it does not name is UNKNOWN, naming the label: the identity of a
    Bun case holds its file's path in the repository, which that directory alone gives.

    A report is matched to a test action by the path the run wrote it to, which ties bytes to a
    path and not to a producer: another run's tree, laid out the same way, matches as well. So
    the gatherer leaves `INVOCATION` beside the reports, and a tree that names another run, or
    none, is UNKNOWN rather than read as this run's."""
    bep = read_bep(bep_path)
    run = run_id or bep["invocation"] or str(bep_path)
    directories = bun_directories or {}
    by_label = {}
    for result in bep["results"]:
        by_label.setdefault(result["label"], []).append(result)
    labels = sorted(set(by_label) | set(bep["summaries"]))
    targets = []
    unknown = []
    if not labels:
        unknown.append(f"{bep_path}: the build event file names no test action")
    if role not in ROLES:
        unknown.append(f"{bep_path}: the run names the role {role!r}, which is none of "
                       f"{', '.join(ROLES)}")
    if not configuration:
        unknown.append(f"{bep_path}: the run names no configuration it ran in")
    if bep["options"] is None:
        unknown.append(f"{bep_path}: the events record no parsed options, so nothing says "
                       "whether the run left tests out by name")
    if commit and bep["commit"] and commit != bep["commit"]:
        unknown.append(f"{bep_path}: the run was given the commit {commit} and its events name "
                       f"{bep['commit']}")
    named = commit or bep["commit"]
    if not named:
        unknown.append(f"{bep_path}: neither the run nor its events name a commit")
    if not bep["invocation"]:
        unknown.append(f"{bep_path}: the events name no invocation, so nothing ties the reports "
                       "of this tree to this run")
    gathered = _gathered_invocation(testlogs)
    if gathered is None:
        unknown.append(f"{testlogs}: the test-logs tree names no run, so nothing ties its reports "
                       "to the events of this one")
    elif gathered != bep["invocation"]:
        unknown.append(f"{testlogs}: the test-logs tree was written by the run {gathered} and "
                       f"these events are of {bep['invocation']}")
    for label in labels:
        attempts = by_label.get(label, [])
        cached = any(attempt["cached"] for attempt in attempts)
        runs = len({attempt["run"] for attempt in attempts}) or 1
        status = bep["summaries"].get(label) or (attempts[0]["status"] if attempts else "NO_STATUS")
        found = report_paths(testlogs, label)
        if not attempts:
            unknown.append(f"{label}: the build event file names no test action of it, so no "
                           "result of it names its attempt")
        tests = []
        read = []
        for report_path in found:
            relative = report_path.name
            try:
                relative = str(report_path.relative_to(testlogs))
            except ValueError:
                pass
            claimed = _claimed_by(attempts, relative)
            identity = _identity(claimed[0]) if len(claimed) == 1 else None
            if identity is None and attempts:
                # A report that no test action of this run claims is another run's, left in a
                # test-logs tree this one reuses. Its rows are no result of this run, and taking
                # them would set one run's results against another's.
                unknown.append(f"{label}: {len(claimed)} test actions of the build event file "
                               f"claim the report {relative}, so what it holds is no result of "
                               "this run")
                continue
            read.extend(claimed)
            try:
                for name, result in read_report(report_path, directories.get(label)):
                    tests.append({"name": name, "result": result, "attempt": identity})
            except Incomplete as error:
                unknown.append(f"{label}: {error}")
        for attempt in attempts:
            if attempt in read:
                continue
            unknown.append(
                f"{label}: the build event file names the test action "
                f"{_name_attempt(_identity(attempt))}, whose report {attempt['xml_uri']} "
                "this tree does not hold, so what that attempt ran is unread")
        if not found:
            unknown.append(f"{label}: no report under {testlogs}")
        targets.append({
            "label": label,
            "status": status,
            "cached": cached,
            "runs": runs,
            "tests": tests,
        })
    return {
        "schema": "legion.inventory.observations.v1",
        "run": run,
        "invocation": bep["invocation"],
        "commit": named,
        "configuration": configuration,
        "options": bep["options"],
        "role": role,
        "targets": targets,
        "unknown": sorted(unknown),
    }
