"""The plan, the static census and a run's evidence merged into legion.inventory.v1.

The expected tests of a target are made without the test selector, the changed runner or the
job's target selection: a Go target's names come from its binary's `-test.list`, the arguments,
tags and shard of its variant, the subtests the uncached run reported, and the constant names of
the source; a Bun target's from the uncached run and the literal rows of the files it runs.
"""

import re

from inventory import evidence

SCHEMA = "legion.inventory.v1"
EVIDENCE_ORDER = ("graph", "list", "run", "source", "declared", "hand")


class HandList(Exception):
    """The hand-written list is malformed; the message names the row."""


def read_hand(path):
    """The rows of `unreported-cases.tsv`: three tab-separated columns, `target`, `case` and
    `reason`, a `#` header comment, sorted. A malformed or duplicate row is an error."""
    rows = []
    seen = set()
    with open(path) as handle:
        for number, raw in enumerate(handle, 1):
            line = raw.rstrip("\n")
            if not line.strip() or line.startswith("#"):
                continue
            parts = line.split("\t")
            if len(parts) != 3 or not all(parts):
                raise HandList(f"{path}:{number}: a row is not three non-empty tab-separated columns")
            target, case, reason = parts
            if (target, case) in seen:
                raise HandList(f"{path}:{number}: duplicate row for {target} {case}")
            seen.add((target, case))
            rows.append({"target": target, "case": case, "reason": reason})
    if rows != sorted(rows, key=lambda row: (row["target"], row["case"])):
        raise HandList(f"{path}: the rows are not sorted")
    return rows


def _split_top(pattern, skip):
    """The top-level matchers of a Go `-test.run`/`-test.skip` pattern, as `topPatterns` reads
    it: split on an unescaped `|` outside groups and classes, then take the part before the first
    unescaped top-level `/`. A skip keeps only alternatives that name no subtest."""
    if not pattern:
        return []
    out = []
    start, end, group, cls = 0, -1, 0, 0
    i = 0
    length = len(pattern)
    while i <= length:
        if i == length or (pattern[i] == "|" and group == 0 and cls == 0):
            stop = end if end >= 0 else i
            if not skip or end < 0:
                out.append(re.compile(pattern[start:stop]))
            start, end = i + 1, -1
            i += 1
            continue
        character = pattern[i]
        if character == "\\":
            i += 1
        elif character == "[":
            cls += 1
        elif character == "]":
            cls = max(cls - 1, 0)
        elif character == "(" and cls == 0:
            group += 1
        elif character == ")" and cls == 0 and group > 0:
            group -= 1
        elif character == "/" and cls == 0 and group == 0 and end < 0:
            end = i
        i += 1
    return out


def selects(name, run, skip):
    """Whether Go's own reading of `-test.run` and `-test.skip` runs the top-level test `name`."""
    if run and not any(pattern.search(name) for pattern in run):
        return False
    return not any(pattern.search(name) for pattern in skip)


def shard_positional(declared, shards, index):
    """The shard's membership as rules_go reads it: of the binary's declared tests, in order,
    the InternalTests whose position modulo the count is the index. Fuzz and Example targets are
    in every shard, which the generator does not partition."""
    result = []
    position = 0
    for name in declared:
        if name.startswith("Test"):
            if position % shards == index:
                result.append(name)
            position += 1
        else:
            result.append(name)
    return result


def target_status(tests, unknown):
    """A target is complete only where nothing of it is unknown and it names an expected test:
    an enumeration that named nothing has not passed."""
    return "complete" if tests and not unknown else "unknown"


def _order(evidence_kinds):
    return [kind for kind in EVIDENCE_ORDER if kind in evidence_kinds]


def _top_level(name):
    return name.split("/", 1)[0]


def declared_matches(package, import_path):
    """Whether a declared row's import path names the Bazel package of a target.

    The row names a Go import path, `<host>/<owner>/<module>/<rest>`; the target names a Bazel
    package. A package of that module ends with `<rest>`, and, where the module has a directory
    of its own, with `<module>/<rest>` too. The module's own word is required where the tree
    carries it, so a row of one module never excuses the like-named package of another: two
    modules of this repository both hold `internal/store`.
    """
    parts = [part for part in import_path.strip("/").split("/") if part]
    if len(parts) < 3 or "." not in parts[0]:
        tail = "/".join(parts)
        return bool(tail) and (package == tail or package.endswith("/" + tail))
    module, rest = parts[2], "/".join(parts[3:])
    if not rest:
        return package == module or package.endswith("/" + module)
    if package == rest:
        return True
    qualified = f"{module}/{rest}"
    return package == qualified or package.endswith("/" + qualified)


def _declared_conditions(name, label, skips):
    package = label[2:].split(":")[0]
    return [row for row in skips
            if row["test"] == name and declared_matches(package, row["import_path"])]


def _conditional(name, label, skipped_run, skips, skips_path, case_skips):
    """The configuration in which a self-skipping test really runs, and whether the target is
    UNKNOWN because the run skipped the test and nothing names that configuration.

    A configuration names the variables or the inputs of the run that makes the test run. A
    declared row whose reason names no variable gives its reason, which a person wrote for this
    purpose; a source skip gives only the variables the scan could name, since the condition of
    the code says nothing about what would satisfy it.
    """
    declared = _declared_conditions(name, label, skips) if skips else []
    native = [row for row in case_skips if row.get("Name") == name]
    if name not in skipped_run and not declared and not native:
        return None, False
    configuration = []
    for row in declared:
        for item in row["configuration"] or [row["runs_when"]]:
            if item not in configuration:
                configuration.append(item)
    for row in native:
        for variable in [*row.get("Environment", []), *row.get("EnvironmentExpressions", [])]:
            if variable not in configuration:
                configuration.append(variable)
    if not configuration:
        return None, name in skipped_run
    runs_when = declared[0]["runs_when"] if declared else native[0]["Expression"]
    evidence_lines = []
    if name in skipped_run:
        evidence_lines.append("run:skipped")
    for row in declared:
        evidence_lines.append(f"declared:{skips_path}:{row['line']}")
    for row in native:
        evidence_lines.append(f"source:{row['File']}:{row['Line']}")
    return {
        "runs_when": runs_when,
        "configuration": configuration,
        "evidence": evidence_lines,
    }, False


def _absent_reason(subtest, declared, filtered, shard_set, skipped_run, case_files, conditional):
    top = subtest["Test"]
    if declared is not None and top not in declared:
        return "its test is not in the binary"
    if top not in filtered:
        return "its top-level test is filtered out by -test.run or -test.skip"
    if shard_set is not None and top not in shard_set:
        return "its test is in another shard"
    if top in skipped_run:
        configuration = conditional.get(top, {}).get("configuration") if conditional else None
        detail = ", ".join(configuration) if configuration else "no configuration"
        return f"its top-level test ran and was reported as skipped (needs {detail})"
    if case_files is not None and subtest["File"] not in case_files:
        return "its file is not matched by the target's build tags"
    return None


def _hand_cases(label, hand):
    return {row["case"] for row in hand if row["target"] == label}


def _bun_file_prefix(path):
    """The start of every case identity of a Bun file: the compact JSON array of its path, left
    open for the describes and the case name that follow it."""
    return evidence.bun_case_id([path])[:-1] + ","


def _read_optional(directory, name, unknown):
    """The names of a list, or None where the file is absent. A file that is there and holds no
    name is not absent: it is UNKNOWN, and named."""
    if directory is None:
        return None
    path = directory / name
    if not path.is_file():
        return None
    try:
        return evidence.read_list(path)
    except evidence.Incomplete as error:
        unknown.append(str(error))
        return None


def _routes(label, what, binary, runner, unknown):
    """The names a target declares, read by both routes, and the record of which route they came
    from.

    `binary` is what the unchanged test binary itself listed, which the collector ran; `runner` is
    what the run left behind, written by the runner under test. A route is absent where it gave no
    readable list. The record names the route the names were taken from, whether the other route
    held the same names, and the routes that were absent, so a reader of an entry can tell which
    route it rests on. The inventory judges a run without trusting the runner, so the two
    disagreeing is a finding.
    """
    record = {
        "route": "binary" if binary is not None else "runner" if runner is not None else None,
        "confirmed": False,
        "absent": [name for name, names in (("binary", binary), ("runner", runner))
                   if names is None],
    }
    if binary is not None and runner is not None:
        if set(binary) == set(runner):
            record["confirmed"] = True
        else:
            unknown.append(
                f"{label}: the two routes to its {what} disagree "
                f"(only in the binary's own listing: {sorted(set(binary) - set(runner))}; "
                f"only in the lists the run left: {sorted(set(runner) - set(binary))})")
    elif record["route"] == "runner":
        # The inventory judges a run without trusting the runner, and this route is the runner's
        # own account of what it declared. Nothing else confirms it, so the target is UNKNOWN.
        unknown.append(
            f"{label}: the only route to its {what} is the lists the run left, which the runner "
            "under test writes: the unchanged binary's own listing is absent, so nothing the "
            "runner did not write names them")
    return (binary if binary is not None else runner), record


def _go_target(target, *, root, census_names, cases, bun_rows, lists_dir, shard_lists_dir,
               run_lists_dir, testlogs_dir, skips, skips_path, hand):
    label = target["label"]
    unknown = list(target.get("unknown", []))
    mangled = evidence.mangle(label)
    variant = target.get("variant")
    binary = target.get("binary")
    out = {
        "label": label,
        "runner": target["runner"],
        "binary": binary,
        "variant": variant,
        "tests": [],
        "absent": [],
        "computed": [],
        "routes": {},
        "unknown": unknown,
    }
    if variant is None or binary is None:
        unknown.append(f"{label}: the plan gives no Go variant")
        out["status"] = target_status(out["tests"], unknown)
        return out

    declared, out["routes"]["declared"] = _routes(
        label, "declared tests",
        _read_optional(lists_dir, f"{mangled}.txt", unknown),
        _read_optional(run_lists_dir, f"{mangled}.txt", unknown), unknown)
    if declared is None:
        unknown.append(f"{label}: no -test.list of {binary} was given")

    run = _split_top(variant.get("Run", ""), False)
    skip = _split_top(variant.get("Skip", ""), True)
    filtered = [name for name in (declared or []) if selects(name, run, skip)]

    shard_set = None
    if variant.get("Shards", 1) > 1:
        membership, out["routes"]["shard"] = _routes(
            label, "shard membership",
            _read_optional(shard_lists_dir, f"{mangled}.txt", unknown),
            _read_optional(run_lists_dir, f"{mangled}.shard.txt", unknown), unknown)
        positional = shard_positional(declared or [], variant["Shards"], variant["Shard"])
        if membership is not None:
            if set(membership) != set(positional):
                unknown.append(
                    f"{label}: the shard list disagrees with the positional reading "
                    f"(only in list: {sorted(set(membership) - set(positional))}; "
                    f"only positional: {sorted(set(positional) - set(membership))})")
            shard_set = set(membership)
        elif declared is None:
            unknown.append(f"{label}: the variant has shards but no -test.list to read them")
            shard_set = set()
        else:
            unknown.append(
                f"{label}: no measured shard membership was given, so its shard is only the "
                "positional reading of the -test.list")
            shard_set = set(positional)
    own = [name for name in filtered if shard_set is None or name in shard_set]
    own_set = set(own)

    paths = evidence.report_paths(testlogs_dir, label) if testlogs_dir else []
    reported = set()
    skipped_run = set()
    subtests_run = []
    writers, failed = set(), set()
    for report_path in paths:
        try:
            for name, result in evidence.read_go_report(report_path):
                reported.add(name)
                if result == "skip":
                    skipped_run.add(name)
                elif result == "fail":
                    failed.add(name)
                if "/" in name and _top_level(name) in own_set:
                    subtests_run.append(name)
            writers.add(evidence.report_writer(report_path))
        except evidence.Incomplete as error:
            unknown.append(str(error))
    if not paths:
        unknown.append(f"{label}: no uncached run report under {testlogs_dir}")
    if writers == {"bazel"} and failed:
        unknown.append(_ended_unreported(label))

    if census_names is None:
        unknown.append(f"{label}: no static census of its sources")
    census_set = set(census_names or [])

    answer = cases.get(label)
    if answer is None:
        unknown.append(f"{label}: no static subtest census (cases answer) for it")
    else:
        unknown.extend(answer.get("Unknown") or ())
    subtests = answer.get("Subtests", []) if answer else []
    computed_rows = answer.get("Computed", []) if answer else []
    case_skips = answer.get("Skips", []) if answer else []
    case_files = set(answer.get("Files", [])) if answer else None
    subtest_names = {row["Name"] for row in subtests}
    hand_cases = _hand_cases(label, hand)
    for case in sorted(hand_cases):
        if "/" not in case and case not in own_set:
            unknown.append(f"{label}: the hand-written list names {case}, which is no test this "
                           "target runs by its binary's own listing")

    expected = {}
    for name in own:
        kinds = {"list"}
        if name in reported:
            kinds.add("run")
        if name in census_set:
            kinds.add("source")
        expected[name] = {"name": name, "kind": "top", "evidence": _order(kinds)}

    for name in sorted(set(subtests_run) | {case for case in hand_cases if "/" in case}):
        kinds = set()
        if name in reported:
            kinds.add("run")
        if name in subtest_names:
            kinds.add("source")
        if name in hand_cases:
            kinds.add("hand")
        if not kinds:
            continue
        expected.setdefault(name, {"name": name, "kind": "sub", "evidence": []})
        expected[name]["evidence"] = _order(kinds)

    conditionals = {}
    for name, test in expected.items():
        condition, needs = _conditional(name, label, skipped_run, skips, skips_path, case_skips)
        if needs:
            unknown.append(
                f"{label}: {name}: reported skipped with no configuration that makes it run")
        elif condition is not None:
            conditionals[name] = condition
            test["conditional"] = condition

    for subtest in subtests:
        name = subtest["Name"]
        if name in expected:
            continue
        reason = _absent_reason(subtest, declared, filtered, shard_set, skipped_run,
                                case_files, conditionals)
        if reason is None:
            unknown.append(f"{name}: a constant subtest with no derived reason it is absent")
        else:
            out["absent"].append({"name": name, "reason": reason})

    prefixes = set()
    for row in computed_rows:
        path = [row["Test"], *row.get("Path", [])]
        prefix = "/".join(path)
        prefixes.add(prefix)
        listed = any(case.rsplit("/", 1)[0] == prefix for case in hand_cases)
        out["computed"].append({
            "site": f"{row['File']}:{row['Line']}",
            "test": row["Test"],
            "expression": row["Expression"],
            "listed": listed,
        })

    out["tests"] = [expected[name] for name in sorted(expected)]
    out["absent"].sort(key=lambda item: item["name"])
    out["computed"].sort(key=lambda item: item["site"])
    out["status"] = target_status(out["tests"], unknown)
    return out


def _bun_target(target, *, bun_rows, testlogs_dir, skips, skips_path, hand):
    label = target["label"]
    unknown = list(target.get("unknown", []))
    section = target.get("bun")
    out = {
        "label": label,
        "runner": target["runner"],
        "bun": section,
        "tests": [],
        "computed": [],
        "unknown": unknown,
    }
    if section is None:
        unknown.append(f"{label}: the plan gives no Bun command")
        out["status"] = target_status(out["tests"], unknown)
        return out
    directory = section["directory"]

    paths = evidence.report_paths(testlogs_dir, label) if testlogs_dir else []
    run_cases = set()
    skipped_run = set()
    for report_path in paths:
        try:
            for name, result in evidence.read_bun_report(report_path, directory):
                run_cases.add(name)
                if result == "skip":
                    skipped_run.add(name)
        except evidence.Incomplete as error:
            unknown.append(str(error))
    if not paths:
        unknown.append(f"{label}: no uncached run report under {testlogs_dir}")

    hand_cases = _hand_cases(label, hand)
    static = set()
    for path in section["files"]:
        row = bun_rows.get(path)
        if row is None:
            unknown.append(f"{label}: {path}: no scan of the source, so it names no case")
            continue
        if row.get("computedNames"):
            prefix = _bun_file_prefix(path)
            out["computed"].append({
                "site": path,
                "test": None,
                "expression": "a computed Bun test name",
                "listed": any(case.startswith(prefix) for case in hand_cases),
            })
        # The rows the scan read are the names the file registers literally. A file that also
        # computes a name still names these, and only the computed one is left out.
        for parts in row.get("staticRows") or ():
            static.add(evidence.bun_case_id(parts))

    for name in sorted(run_cases | static | hand_cases):
        kinds = set()
        if name in run_cases:
            kinds.add("run")
        if name in static:
            kinds.add("source")
        if name in hand_cases:
            kinds.add("hand")
        case = {"name": name, "kind": "case", "evidence": _order(kinds)}
        condition, needs = _conditional(name, label, skipped_run, skips, skips_path, ())
        if needs:
            unknown.append(
                f"{label}: {name}: a Bun case reported skipped with no configuration that makes it run")
        elif condition is not None:
            case["conditional"] = condition
        out["tests"].append(case)

    out["status"] = target_status(out["tests"], unknown)
    return out


def _bazel_cases(executable, shards):
    """The case of each report Bazel writes for a test that wrote none: the file it ran, and for
    a rule Bazel shards, that file with the shard it ran, as its test-logs tree holds one report
    for each shard."""
    if shards < 1:
        return [executable]
    return [f"{executable}_shard_{number}/{shards}" for number in range(1, shards + 1)]


def _ended_unreported(label):
    """Why the report of a failed test that wrote none says nothing of the target. Bazel writes
    one failed case whether a test of many cases was killed before it reported them or a test of
    one case failed, and the two reports have one shape."""
    return (f"{label}: its test failed and wrote no report, so the report is Bazel's one failed "
            "case and nothing says which tests the target holds until an evidence run passes")


def _harness_target(target, *, testlogs_dir, skips, skips_path):
    """A public test whose runner enumerates no case of its own, read by the writer of its report.

    Where the test wrote no report, Bazel writes one, whose single case is named after the file
    Bazel ran. That name comes from the plan, which has it from the configured graph, so it is
    derived from the rule and from no run's account of itself; a report that holds another name,
    and a target nothing names the file of, are UNKNOWN and named.

    Bazel's one case stands for the target only where it passed. A test that ended before it wrote
    its report leaves the same one case, failed, however many it holds, so a target whose case no
    attempt passed expects nothing and is UNKNOWN.

    Where the test wrote its own report, nothing but a run that executed it names its cases, so
    they are those of this evidence run, which `compare` refuses where it is the run under test.

    `writer` says which of the two it is, and `compare` holds every run to it: a run whose report
    came from the other writer did not report the same thing, whatever names it holds."""
    label = target["label"]
    unknown = list(target.get("unknown", []))
    executable = target.get("executable")
    out = {"label": label, "runner": "target", "executable": executable, "writer": None,
           "tests": [], "unknown": unknown}
    paths = evidence.report_paths(testlogs_dir, label) if testlogs_dir else []
    if not paths:
        unknown.append(f"{label}: no uncached run report under {testlogs_dir}")
    writers, reported, passed, skipped_run = set(), set(), set(), set()
    for report_path in paths:
        try:
            for name, result in evidence.read_report(report_path):
                reported.add(name)
                if result == "pass":
                    passed.add(name)
                elif result == "skip":
                    skipped_run.add(name)
            writers.add(evidence.report_writer(report_path))
        except evidence.Incomplete as error:
            unknown.append(str(error))
    if len(writers) > 1:
        unknown.append(f"{label}: Bazel wrote some of its reports and the test wrote others, so "
                       "nothing says which names it is to report")
    elif writers == {"bazel"} and reported - passed:
        unknown.append(_ended_unreported(label))
    elif writers == {"bazel"}:
        out["writer"] = "bazel"
        if executable is None:
            unknown.append(f"{label}: Bazel wrote its report, and nothing names the file Bazel "
                           "runs for it, so its one case is named by that run alone")
        else:
            expected = _bazel_cases(executable, target.get("shards") or 0)
            if set(expected) != reported:
                unknown.append(
                    f"{label}: the report Bazel wrote and the graph name its cases differently "
                    f"(only in the report: {sorted(reported - set(expected))}; "
                    f"only in the graph: {sorted(set(expected) - reported)})")
            out["tests"] = [
                {"name": name, "kind": "target",
                 "evidence": _order({"graph"} | ({"run"} if name in reported else set()))}
                for name in expected]
    elif writers == {"test"}:
        out["writer"] = "test"
        for name in sorted(reported):
            case = {"name": name, "kind": "case", "evidence": ["run"]}
            condition, needs = _conditional(name, label, skipped_run, skips, skips_path, ())
            if needs:
                unknown.append(f"{label}: {name}: a case reported skipped with no configuration "
                               "that makes it run")
            elif condition is not None:
                case["conditional"] = condition
            out["tests"].append(case)
    out["status"] = target_status(out["tests"], unknown)
    return out


def read_labels(path):
    """The mangled-name-to-label map collect.sh writes beside the per-target evidence
    directories, one `<mangled>\\t<label>` a line."""
    rows = {}
    with open(path) as handle:
        for raw in handle:
            line = raw.rstrip("\n")
            if not line:
                continue
            mangled, _, label = line.partition("\t")
            if not mangled or not label:
                raise evidence.Incomplete(f"{path}: a row is not <mangled>\\t<label>")
            rows[mangled] = label
    return rows


def label_collisions(labels, mapping):
    """Each pair of distinct labels that share a mangled name, since the per-target evidence
    directories are keyed by that name and a collision would read one target's evidence for
    another. The labels.tsv map, where given, must round-trip each label through its mangle."""
    lines = []
    by_mangled = {}
    for label in labels:
        by_mangled.setdefault(evidence.mangle(label), []).append(label)
    for mangled, shared in sorted(by_mangled.items()):
        if len(shared) > 1:
            lines.append(f"the labels {', '.join(sorted(shared))} share the on-disk name {mangled}")
        elif mapping is not None and mapping.get(mangled) not in (None, shared[0]):
            lines.append(f"the labels map binds {mangled} to {mapping[mangled]}, not {shared[0]}")
    return lines


def build(plan_doc, *, root, census, cases, bun_rows, lists_dir, shard_lists_dir, run_lists_dir,
          testlogs_dir, skips, skips_path, hand, commit, labels=None, unreadable=None, unread=(),
          bep=None):
    """The inventory: one target for each plan entry, merging the static census and the run's
    evidence. The file is complete only when every target is complete and it names a target.

    `unreadable` names what the gatherer of this evidence could not read, so a list the inventory
    was to be built from and was not makes the file UNKNOWN rather than silently leaving its rows
    out. It is None where nothing gives the gatherer's account, whether nobody asked for it or
    the file that holds it could not be read, and the file records and names that: a gathering
    that reported UNKNOWN and a gatherer nobody read are otherwise one document.
    `unread` names what the caller itself could not read while assembling this build.

    `bep` is the build event file of the run that wrote the reports. The subtests and the skips
    of the inventory come from that run, so the file records it as `evidence_run`, and a run that
    left tests out by name, or whose command line holds a word nothing here knows, makes the file
    UNKNOWN as it does the observations of that run.

    `restricted` and `excluded` are the public test targets the plan's target selection left out
    and the tests no full run selects, so that the file accounts for every test target."""
    unknown = [*(unreadable or ()), *unread, *plan_doc.get("unknown", ())]
    if unreadable is None:
        unknown.append("nothing says what the gatherer of this evidence could not read, so a "
                       "gathering that reported UNKNOWN reads as one that found everything")
    restricted = plan_doc.get("restricted")
    if restricted is None:
        unknown.append("the plan does not say whether it holds every public test target or a "
                       "selection of them")
    excluded = plan_doc.get("excluded")
    if excluded is None:
        unknown.append("the plan does not say which tests no full run selects, so nothing "
                       "accounts for a target the inventory holds no list for")
    evidence_run = None
    if bep is None:
        unknown.append("no build event file of the run that wrote the reports was given, so "
                       "nothing says which run the inventory is made from")
    else:
        read = evidence.read_bep(bep)
        evidence_run = {key: read[key] for key in ("invocation", "options", "option_words")}
        unknown.extend(evidence.run_problems(bep, read, testlogs_dir))
        filtered = evidence.filters(read["options"] or ())
        if filtered:
            unknown.append(f"{bep}: the run the inventory is made from ran with "
                           f"{', '.join(filtered)}, so tests were left out of it by name")
    mapping = None
    if labels:
        try:
            mapping = read_labels(labels)
        except evidence.Incomplete as error:
            unknown.append(str(error))
    unknown.extend(label_collisions([target["label"] for target in plan_doc["targets"]], mapping))
    cases_by_label = {answer["Label"]: answer for answer in cases}
    planned = {target["label"] for target in plan_doc["targets"]}
    census_by_label = {}
    for answer in census:
        label = answer.get("Label")
        if label not in planned:
            unknown.append(
                f"the census answers for {label}, which is no target of the plan")
            continue
        census_by_label[label] = answer.get("Names", [])

    targets = []
    for target in plan_doc["targets"]:
        runner = target.get("runner")
        if runner in ("go", "go+bun"):
            built = _go_target(
                target, root=root, census_names=census_by_label.get(target["label"]),
                cases=cases_by_label, bun_rows=bun_rows, lists_dir=lists_dir,
                shard_lists_dir=shard_lists_dir, run_lists_dir=run_lists_dir,
                testlogs_dir=testlogs_dir, skips=skips, skips_path=skips_path, hand=hand)
            if runner == "go+bun" and target.get("bun"):
                bun = _bun_target(target, bun_rows=bun_rows, testlogs_dir=testlogs_dir,
                                  skips=skips, skips_path=skips_path, hand=hand)
                built["bun"] = bun["bun"]
                built["tests"].extend(bun["tests"])
                built["computed"].extend(bun["computed"])
                built["unknown"].extend(line for line in bun["unknown"]
                                        if "no uncached run report" not in line)
                built["status"] = target_status(built["tests"], built["unknown"])
        elif runner == "bun":
            built = _bun_target(target, bun_rows=bun_rows, testlogs_dir=testlogs_dir,
                                skips=skips, skips_path=skips_path, hand=hand)
        else:
            built = _harness_target(target, testlogs_dir=testlogs_dir, skips=skips,
                                    skips_path=skips_path)
        targets.append(built)

    complete = bool(targets) and not unknown and all(t["status"] == "complete" for t in targets)
    if not targets:
        unknown.append("the inventory names no target")
    return {
        "schema": SCHEMA,
        "commit": commit,
        "status": "complete" if complete else "unknown",
        "restricted": restricted,
        "excluded": excluded,
        "unreadable": None if unreadable is None else list(unreadable),
        "evidence_run": evidence_run,
        "targets": targets,
        "unknown": sorted(unknown),
    }


def problems(document):
    """Each item a non-complete inventory is about, named."""
    lines = list(document["unknown"])
    for target in document["targets"]:
        if target["status"] != "complete":
            if target["unknown"]:
                lines.extend(target["unknown"])
            else:
                lines.append(f"{target['label']}: names no expected test")
    return lines
