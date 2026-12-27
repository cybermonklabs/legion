"""Readers of the artefacts a test run leaves, each naming what it could not read.

Every reader raises `Incomplete` where it enumerated nothing rather than returning an
empty answer that reads as a clean one: an empty `-test.list`, a report with no case, a
declared-skip list with no row. The build and observe steps turn that into UNKNOWN.

`ends` is the one place that decides whether a result ends a name, and every reader of a run
calls it: two places deciding it is two rules, and the comparison is only as good as the
stricter of them.
"""

import json
import re
import xml.etree.ElementTree as ElementTree

MANGLE = re.compile(r"[^A-Za-z0-9._-]")
ENV_TOKEN = re.compile(r"[A-Z][A-Z0-9_]+")
LABEL = re.compile(r"//[A-Za-z0-9_@./+-]*:[A-Za-z0-9_@./+-]+")
# A case the converter could not see end: it says that the test started, and nothing more.
UNFINISHED = "unfinished"
# The results a report can hold for a case, and the two that can end a name.
RESULTS = ("pass", "fail", "skip", UNFINISHED)
TERMINAL = ("pass", "fail")
ROLES = ("reference", "under-test", "decision", "control")
# A run's own command line is read by one rule: a word is known, or it is UNKNOWN and named. A
# reader that keeps the options it knows and drops the rest is blind to every option nobody
# thought of. `tools/testkeys/ci.go` reads the same command line by the same rule. A word can
# carry a credential, so an UNKNOWN never shows a value, and no value that could hold one is kept.
#
# The options that say how often, how long and in how many shards a test runs. They are recorded,
# since a reader of the run needs them, and none of them leaves a test out by name.
HOW_OFTEN = re.compile(r"^--(no)?(cache_test_results|runs_per_test|flaky_test_attempts|"
                       r"test_timeout|test_sharding_strategy)(=|$)")
# The options this repository passes that leave the tests of a target alone: `.bazelrc`,
# `.github/actions/setup-bazel`, the workflows, `bazel/full-suite.sh` and the build Job runner.
# An option none of them passes is not here: `--platforms`, for one, decides which files compile.
LEAVES_TESTS_ALONE = re.compile(
    r"^--(no)?("
    # What the run says, and where it reads and writes.
    r"config|enable_platform_specific_config|color|experimental_ui_max_stdouterr_bytes|"
    r"test_output|zip_undeclared_test_outputs|verbose_failures|build_metadata|build_event_\w+|"
    r"execution_log_compact_file|symlink_prefix|downloader_config|lockfile_mode|disk_cache|"
    r"repository_cache|repo_contents_cache|remote_\w+|experimental_remote_\w+|"
    r"experimental_circuit_breaker_strategy|incompatible_remote_local_fallback_for_remote_cache|"
    # How it runs its actions.
    r"keep_going|jobs|local_resources|rewind_lost_inputs|sandbox_\w+|spawn_strategy|"
    r"incompatible_strict_action_env|"
    # Which whole targets it runs. A target they drop has no result, which the comparison names.
    r"target_pattern_file|build_tests_only|build_tag_filters|test_tag_filters|test_size_filters|"
    r"skip_incompatible_explicit_targets"
    r")(=|$)")
# The Starlark settings that leave the tests of a target alone: two of `.bazelrc`, and
# `//bazel/go:record`, under which every Go package compiles a rewritten copy of each of its own
# sources and one generated registration file (`bazel/go/record.bzl`), so no test file is left out
# and no test is added. Any other is UNKNOWN: `--@rules_go//go/config:tags` decides which test
# files compile at all.
SETTINGS_LEAVE_TESTS_ALONE = re.compile(
    r"^--(@@?(rules_itest\+?//:allow_configuring_tmpdir|rules_go\+?//go/config:gc_linkopts)|"
    r"(@@?)?//bazel/go:record)(=|$)")
# An option that sets a variable is judged by the variable. `--action_env` reaches a test action
# as `--test_env` does; `--repo_env` reaches repository rules alone, so any variable of it is known.
ENV_OPTIONS = ("--test_env", "--action_env", "--repo_env")
# The variables this repository gives its tests, in the inventory's own runs or in CI's.
ENVIRONMENT = {
    "PATH", "HOME", "LEGION_GH_PATH", "GO_TEST_WRAP_TESTV", "CI", "GITHUB_ACTIONS",
    "LEGION_PLATFORM", "GOMODCACHE", "GOCACHE", "GOPATH", "GOPROXY", "GOROOT",
    "LEGION_BASE_REQUIRED", "LEGION_BASE_SHA", "LEGION_TEST_SANDBOX", "GITHUB_REPOSITORY",
    "DOCS_SITE_KEEP_SITE",
}
VARIABLE = re.compile(r"[A-Za-z_][A-Za-z0-9_]*")
FLAG = re.compile(r"--?[A-Za-z@/][\w@/+~:.-]*")
# The test arguments that leave the set of tests alone, and the programs `.bazelrc` runs each
# test under.
ARGUMENTS = {"-test.v", "--test.v"}
RUN_UNDER = {"//bazel/sh:test_path", "//bazel/sh:test_path_ci"}
# The spellings that leave tests out by name. A Go test binary takes `-test.run` and
# `-test.skip`, and rules_go passes the two-dash forms through as well; Bazel's `--test_filter`
# sets `TESTBRIDGE_TEST_ONLY`, which `bazel/go/wrapper.sh` and the generated test main read, and
# which a `--test_env` or an `--action_env` can set on its own; the Bun runner of this repository
# takes `-t` and `--test-name-pattern` (`bazel/casecap/bun_timeouts.py`, `VALUE_FLAGS`).
BY_NAME = ("-test.run", "--test.run", "-test.skip", "--test.skip", "--test_filter",
           "-t", "--test-name-pattern", "TESTBRIDGE_TEST_ONLY")


class Incomplete(Exception):
    """A reader enumerated nothing; the message names the artefact it could not read."""


def ends(result, *, writers, graph_named=False):
    """Whether this result ends a name: the one place that decides it.

    A name is ended by a pass or by a failure that the test itself reported. A skip ends no
    name, whatever declares it: a test that skipped ran nothing of itself. Neither does a case
    the converter could not see end, which is what a killed, timed-out or panicking binary
    leaves behind.

    `writers` is who wrote the reports of the target, as `observe` records them. Bazel writes a
    report only where the test wrote none: one case, named after the file it ran. Its failure is
    the same whether a test of one case failed or a test of many was killed before it reported
    them, so it ends nothing; its pass is the exit status of the program itself, so it ends the
    one case the rule graph names for a target whose runner enumerates none of its own, which
    `graph_named` says, and no name of a target that reports its own cases. Reports from both
    writers say nothing of one name either, since one of the two is of a test that wrote none,
    and a target whose reports had no writer at all left no report to read. `writers` is None
    where the document says nothing of them, which `compare` names wherever the inventory
    expects a writer.
    """
    if result not in TERMINAL:
        return False
    if writers is None:
        return True
    held = list(writers)
    if held == ["bazel"]:
        return result == "pass" and graph_named
    return bool(held) and "bazel" not in held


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


def _case_result(case):
    """What one case of a JUnit report says became of its test.

    A `<failure>` is the failure the events of the run hold for the test itself. An `<error>` is
    a case the converter could not see end: rules_go writes it with `Interrupted` for a test
    that was running at the binary's timeout and with `No pass/skip/fail event found for test`
    for every other state (`toXML` in its bzltestutil/xml.go), and Bazel's own writer with the
    exit status of a test that wrote no report. None of those is a pass or a failure of the
    test, so the result is `unfinished` and it ends nothing."""
    if case.find("error") is not None:
        return UNFINISHED
    if case.find("failure") is not None:
        return "fail"
    if case.find("skipped") is not None:
        return "skip"
    return "pass"


def _go_results(root, path):
    if root.tag != "testsuites":
        raise Incomplete(f"{path}: is not a rules_go testsuites report")
    results = []
    for case in root.iter("testcase"):
        name = case.get("name")
        if not name:
            raise Incomplete(f"{path}: holds an unnamed testcase")
        results.append((name, _case_result(case)))
    if not results:
        raise Incomplete(f"{path}: the report holds no testcase")
    return results


def read_go_report(path):
    """The rules_go testsuites report as (name, result) pairs in document order, each result
    `pass`, `fail`, `skip` or `unfinished`. Duplicates are kept so the caller can find a double
    result."""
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
            result = _case_result(case)
            if line == "" and name == "(unnamed)" and result == "skip":
                continue
            case_file = case.get("file", "")
            joined = f"{directory}/{case_file}" if directory else case_file
            parts = [joined, *parents, name]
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


def report_writer(path):
    """`bazel` where Bazel wrote the report because the test wrote none, `test` where the test
    wrote its own. Bazel's (`tools/test/generate-xml.sh`) is one suite of one case, the two named
    alike after the file it ran, with a run status and no class name. The shape decides and never
    the name, so a Bazel report whose case name is not the file Bazel ran is read as Bazel's and
    refused by its reader for the name."""
    root = _tree(path)
    suites, cases = list(root.iter("testsuite")), list(root.iter("testcase"))
    if (len(suites) == 1 and len(cases) == 1 and cases[0].get("status") == "run"
            and cases[0].get("classname") is None
            and suites[0].get("name") == cases[0].get("name")):
        return "bazel"
    return "test"


def _normalise_label(label):
    label = label.removeprefix("@@")
    label = label.removeprefix("@")
    return label


def filters(words):
    """The by-name filters these words hold. Each word is split at every space and every `=`, so
    a filter passed through `--test_arg` or `--test_env`, or inside a `--run_under` command, is a
    word of its own, and `-t` matches the flag alone rather than the inside of `--test_arg`.

    A `--repo_env` reaches repository rules alone and never a test action, so the variable it
    sets leaves the tests of a target alone whatever it is called."""
    parts = {part
             for word in words
             for field in word.split()
             if not field.startswith("--repo_env=")
             for part in field.split("=")}
    return [spelling for spelling in BY_NAME if spelling in parts]


def _judge_option(word):
    """What the observations keep of one word of a command line, and what is unknown about it;
    each is None where there is nothing to say."""
    flag, _, value = word.partition("=")
    if HOW_OFTEN.match(word) or flag == "--test_filter":
        return word, None
    if LEAVES_TESTS_ALONE.match(word) or SETTINGS_LEAVE_TESTS_ALONE.match(word):
        return None, None
    if flag in ENV_OPTIONS:
        variable = value.partition("=")[0]
        if not VARIABLE.fullmatch(variable):
            return flag, f"the option {flag} with no variable name this reader can read"
        kept = f"{flag}={variable}"
        if flag == "--repo_env" or variable in ENVIRONMENT or variable in BY_NAME:
            return kept, None
        return kept, f"the variable {variable}, which {flag} sets"
    if flag == "--test_arg":
        argument = value.partition("=")[0]
        if argument in ARGUMENTS or argument in BY_NAME:
            return word, None
        if FLAG.fullmatch(argument):
            return f"{flag}={argument}", f"the test argument {argument}"
        return flag, "a test argument that is no flag"
    if flag == "--run_under":
        if value in RUN_UNDER:
            return word, None
        # The command itself can carry a credential, so only the filters in it are kept.
        return " ".join([flag, *filters([value])]), "a --run_under command of its own"
    if FLAG.fullmatch(flag):
        return None, f"the option {flag}"
    return None, "a word that is no option"


def read_options(words):
    """What a run's command line says about the tests it ran: the options a later reader judges,
    and a line for each word nothing here knows to leave the tests of a target alone."""
    kept, unknown = [], []
    for word in words:
        option, unread = _judge_option(word)
        if option is not None:
            kept.append(option)
        if unread is not None:
            line = (f"the run's command line holds {unread}, and nothing says that it leaves the "
                    "tests of a target alone")
            if line not in unknown:
                unknown.append(line)
    return kept, unknown


def read_bep(path):
    """The build event file: its invocation id, commit, the options its own events record, how
    many words of its command line were read, each test result (label, run, shard, attempt,
    status, whether it was a cache hit and its test.xml URI), each test summary, and `unread`, a
    line for each thing in it this reader could not judge. The options and the count are None
    where no event records a command line: a list of no option says nothing unless a reader knows
    how many words it is out of.

    The options are read from the parsed command line and from the canonical one. A Starlark
    setting is in the canonical one alone, so a file without it leaves those settings unread.

    `.github/scripts/ci-failed-targets.py` reads the same file; this follows its reading of the
    testResult and testSummary events and their identities."""
    invocation = commit = None
    parsed_words = []
    canonical_words = []
    unread = []
    results = []
    summaries = {}
    try:
        handle = open(path, "rb")
    except OSError as error:
        return {"invocation": None, "commit": None, "options": None, "option_words": None,
                "unread": [f"the build event file could not be read: {error}"],
                "results": [], "summaries": {}}
    with handle:
        for line in handle:
            if not line.strip():
                continue
            try:
                event = json.loads(line)
            except ValueError:
                # A run the machine killed leaves its last line half written.
                held = "a line of the build event file is no event, so what it held is unread"
                if held not in unread:
                    unread.append(held)
                continue
            if not isinstance(event, dict):
                continue
            ids = event.get("id")
            if not isinstance(ids, dict):
                continue
            if "started" in ids:
                invocation = event.get("started", {}).get("uuid") or invocation
            if "optionsParsed" in ids:
                parsed_words.extend(event.get("optionsParsed", {}).get("cmdLine", ()))
            if "structuredCommandLine" in ids:
                payload = event.get("structuredCommandLine", {})
                if payload.get("commandLineLabel") == "canonical":
                    # The command options alone: a startup option chooses no test, and the
                    # residual is the target selection.
                    canonical_words.extend(
                        option.get("combinedForm", "")
                        for section in payload.get("sections", ())
                        if section.get("sectionLabel") == "command options"
                        for option in section.get("optionList", {}).get("option", ()))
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
                    unread.append("a test result names no target, so nothing says what it is of")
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
    options = option_words = None
    if parsed_words or canonical_words:
        words = [*parsed_words, *(word for word in canonical_words if word not in parsed_words)]
        options, unknown = read_options(words)
        option_words = len(words)
        unread.extend(unknown)
        if not parsed_words:
            unread.append("the events record no parsed command line, so what the run was given "
                          "is read from the canonical one alone")
        if not canonical_words:
            unread.append("the events hold no canonical command line, so the build settings that "
                          "decide which test files compile are unread")
    return {"invocation": invocation, "commit": commit, "options": options,
            "option_words": option_words, "unread": unread,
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


def labels(prose):
    """Each Bazel label prose names, in the order of first appearance. A declared skip names in
    its reason the target that runs the test in the configuration where it runs, and nothing
    else says which target that is."""
    found = []
    for label in LABEL.findall(prose):
        if label not in found:
            found.append(label)
    return found


def read_declared_skips(path):
    """The rows of the EXPECTED_SKIPS list of a database-skips.sh. Each line is a JSON array of an
    import path, a test name and a reason, so that it carries any name exactly; the configuration
    is every environment variable the reason names, `runs_in` is every target it names, and
    `runs_when` is the reason. UNKNOWN where the assignment is absent, holds no row or holds a
    line of another form, which a line that an apostrophe of its own cuts short is."""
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
        try:
            row = json.loads(line)
        except ValueError:
            row = None
        if (not isinstance(row, list) or len(row) != 3
                or not all(isinstance(value, str) and value for value in row)):
            raise Incomplete(f"{path}:{first_line + offset}: malformed EXPECTED_SKIPS row {line!r}")
        import_path, test, prose = row
        rows.append({
            "import_path": import_path,
            "test": test,
            "runs_when": prose,
            "configuration": env_tokens(prose),
            "runs_in": labels(prose),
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
    """The run the gatherer says wrote the reports of this tree, or None where it says none or
    where there is no tree."""
    if testlogs is None:
        return None
    path = testlogs / INVOCATION
    if not path.is_file():
        return None
    return path.read_text().strip() or None


def run_problems(bep_path, bep, testlogs):
    """What is unread about the run a tree of reports came from: what its own events could not
    say, which run it was, and whether that run wrote these reports. `observe` asks it of the
    run it reads, and `build` of the run the inventory is made from."""
    lines = [f"{bep_path}: {line}" for line in bep["unread"]]
    if bep["options"] is None:
        lines.append(f"{bep_path}: the events record no parsed options, so nothing says "
                     "whether the run left tests out by name")
    if not bep["invocation"]:
        lines.append(f"{bep_path}: the events name no invocation, so nothing ties the reports "
                     "of this tree to this run")
    if testlogs is None:
        lines.append(f"{bep_path}: no tree of reports was given, so nothing ties this run to any")
        return lines
    gathered = _gathered_invocation(testlogs)
    if gathered is None:
        lines.append(f"{testlogs}: the test-logs tree names no run, so nothing ties its reports "
                     "to the events of this one")
    elif gathered != bep["invocation"]:
        lines.append(f"{testlogs}: the test-logs tree was written by the run {gathered} and "
                     f"these events are of {bep['invocation']}")
    return lines


def observe(bep_path, testlogs, run_id=None, bun_directories=None, commit=None,
            configuration=None, role=None, unreadable=None, unread=()):
    """The observations of one run: for each test target the build event file names, its overall
    status, whether its result was a cache hit, how many runs it had and the result of each test
    the reports of that target hold, each with the test action that reported it.

    A result names the attempt it came from so that a comparison can tell a retry from a second
    report of one attempt. The run names the commit it tested, the configuration it ran in and
    its role, which a later reader cannot derive: reference, under-test, decision or control.
    `writers` says who wrote each target's reports, Bazel or the test itself: Bazel writes one
    only where the test wrote none, so two runs whose writers differ did not report one thing.

    `bun_directories` binds a label to the directory its Bun runner runs in, as the plan gives
    it. A Bun report of a label it does not name is UNKNOWN, naming the label: the identity of a
    Bun case holds its file's path in the repository, which that directory alone gives.

    A report is matched to a test action by the path the run wrote it to, which ties bytes to a
    path and not to a producer: another run's tree, laid out the same way, matches as well. So
    the gatherer leaves `INVOCATION` beside the reports, and a tree that names another run, or
    none, is UNKNOWN rather than read as this run's.

    `unreadable` names what the gatherer of this run could not read or did not finish. It is None
    where nothing gives the gatherer's account, which the document records and names: a gathering
    that reported UNKNOWN and one whose gatherer was never read are otherwise one document.
    `unread` names what the caller itself could not read."""
    bep = read_bep(bep_path)
    run = run_id or bep["invocation"] or str(bep_path)
    directories = bun_directories or {}
    by_label = {}
    for result in bep["results"]:
        by_label.setdefault(result["label"], []).append(result)
    reported = sorted(set(by_label) | set(bep["summaries"]))
    targets = []
    unknown = [*(unreadable or ()), *unread, *run_problems(bep_path, bep, testlogs)]
    if unreadable is None:
        unknown.append(f"{bep_path}: nothing says what the gatherer of this run could not read, "
                       "so a gathering that reported UNKNOWN reads as one that found everything")
    if not reported:
        unknown.append(f"{bep_path}: the build event file names no test action")
    if role not in ROLES:
        unknown.append(f"{bep_path}: the run names the role {role!r}, which is none of "
                       f"{', '.join(ROLES)}")
    if not configuration:
        unknown.append(f"{bep_path}: the run names no configuration it ran in")
    if commit and bep["commit"] and commit != bep["commit"]:
        unknown.append(f"{bep_path}: the run was given the commit {commit} and its events name "
                       f"{bep['commit']}")
    named = commit or bep["commit"]
    if not named:
        unknown.append(f"{bep_path}: neither the run nor its events name a commit")
    for label in reported:
        attempts = by_label.get(label, [])
        cached = any(attempt["cached"] for attempt in attempts)
        runs = sorted({attempt["run"] for attempt in attempts})
        status = bep["summaries"].get(label) or (attempts[0]["status"] if attempts else "NO_STATUS")
        found = report_paths(testlogs, label)
        if not attempts:
            unknown.append(f"{label}: the build event file names no test action of it, so no "
                           "result of it names its attempt")
        tests = []
        read = []
        writers = set()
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
                writers.add(report_writer(report_path))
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
            "writers": sorted(writers),
            "tests": tests,
        })
    return {
        "schema": "legion.inventory.observations.v1",
        "run": run,
        "invocation": bep["invocation"],
        "commit": named,
        "configuration": configuration,
        "options": bep["options"],
        "option_words": bep["option_words"],
        "role": role,
        "targets": targets,
        "unreadable": None if unreadable is None else list(unreadable),
        "unknown": sorted(unknown),
    }
