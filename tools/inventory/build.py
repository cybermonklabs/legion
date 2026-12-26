"""The plan, the static census and a run's evidence merged into legion.inventory.v1.

The expected tests of a target are made without the test selector, the changed runner or the
job's target selection: a Go target's names come from its binary's `-test.list`, the arguments,
tags and shard of its variant, the subtests the uncached run reported, and the constant names of
the source; a Bun target's from the uncached run and the literal rows of the files it runs.
"""

import re

from inventory import evidence

SCHEMA = "legion.inventory.v1"
EVIDENCE_ORDER = ("list", "run", "source", "declared", "hand")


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


def _order(evidence_kinds):
    return [kind for kind in EVIDENCE_ORDER if kind in evidence_kinds]


def _top_level(name):
    return name.split("/", 1)[0]


def _declared_conditions(name, label, skips, skips_path):
    package = label[2:].split(":")[0]
    tail = package.rsplit("/", 1)[-1]
    matched = [row for row in skips if row["test"] == name]
    if len(matched) > 1:
        narrowed = [row for row in matched if row["import_path"].rstrip("/").endswith("/" + tail)]
        if narrowed:
            matched = narrowed
    return matched


def _conditional(name, label, skipped_run, skips, skips_path, case_skips):
    declared = _declared_conditions(name, label, skips, skips_path) if skips else []
    native = [row for row in case_skips if row["Test"] == name]
    if name not in skipped_run and not declared and not native:
        return None, False
    configuration = []
    for row in declared:
        for variable in row["configuration"]:
            if variable not in configuration:
                configuration.append(variable)
    for row in native:
        for variable in row.get("Environment", []):
            if variable not in configuration:
                configuration.append(variable)
    runs_when = declared[0]["runs_when"] if declared else (native[0]["Expression"] if native else "")
    evidence_lines = []
    if name in skipped_run:
        evidence_lines.append("run:skipped")
    for row in declared:
        evidence_lines.append(f"declared:{skips_path}:{row['line']}")
    for row in native:
        evidence_lines.append(f"source:{row['File']}:{row['Line']}")
    if name in skipped_run and not configuration:
        return None, True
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


def _read_optional(directory, name):
    if directory is None:
        return None
    path = directory / name
    if not path.is_file():
        return None
    try:
        return evidence.read_list(path)
    except evidence.Incomplete:
        return None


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
        "unknown": unknown,
    }
    if variant is None or binary is None:
        unknown.append(f"{label}: the plan gives no Go variant")
        out["status"] = "unknown"
        return out

    declared = _read_optional(lists_dir, f"{mangled}.txt")
    if declared is None:
        declared = _read_optional(run_lists_dir, f"{mangled}.txt")
    if declared is None:
        unknown.append(f"{label}: no -test.list of {binary} was given")

    run = _split_top(variant.get("Run", ""), False)
    skip = _split_top(variant.get("Skip", ""), True)
    filtered = [name for name in (declared or []) if selects(name, run, skip)]

    membership = _read_optional(shard_lists_dir, f"{mangled}.txt")
    if membership is None:
        membership = _read_optional(run_lists_dir, f"{mangled}.shard.txt")
    shard_set = None
    if variant.get("Shards", 1) > 1:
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
            shard_set = set(positional)
    own = [name for name in filtered if shard_set is None or name in shard_set]
    own_set = set(own)

    paths = evidence.report_paths(testlogs_dir, label) if testlogs_dir else []
    reported = set()
    skipped_run = set()
    subtests_run = []
    for report_path in paths:
        try:
            for name, result in evidence.read_go_report(report_path):
                reported.add(name)
                if result == "skip":
                    skipped_run.add(name)
                if "/" in name and _top_level(name) in own_set:
                    subtests_run.append(name)
        except evidence.Incomplete as error:
            unknown.append(str(error))
    if not paths:
        unknown.append(f"{label}: no uncached run report under {testlogs_dir}")

    if census_names is None:
        unknown.append(f"{label}: no static census of its sources")
    census_set = set(census_names or [])

    answer = cases.get(label)
    if answer is None:
        unknown.append(f"{label}: no static subtest census (cases answer) for it")
    subtests = answer.get("Subtests", []) if answer else []
    computed_rows = answer.get("Computed", []) if answer else []
    case_skips = answer.get("Skips", []) if answer else []
    case_files = set(answer.get("Files", [])) if answer else None
    subtest_names = {row["Name"] for row in subtests}
    hand_cases = _hand_cases(label, hand)

    conditionals = {}
    for name in own:
        condition, needs = _conditional(name, label, skipped_run, skips, skips_path, case_skips)
        if needs:
            unknown.append(f"{name}: reported skipped with no configuration that makes it run")
        elif condition is not None:
            conditionals[name] = condition

    expected = {}
    for name in own:
        kinds = {"list"}
        if name in reported:
            kinds.add("run")
        if name in census_set:
            kinds.add("source")
        expected[name] = {"name": name, "kind": "top", "evidence": _order(kinds)}
        if name in conditionals:
            expected[name]["conditional"] = conditionals[name]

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
    out["status"] = "complete" if out["tests"] and not unknown else "unknown"
    return out


def _bun_target(target, *, bun_rows, testlogs_dir, hand):
    label = target["label"]
    unknown = list(target.get("unknown", []))
    mangled = evidence.mangle(label)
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
        out["status"] = "unknown"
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
            continue
        if row.get("staticRows") is None:
            out["computed"].append({"site": path, "test": None,
                                    "expression": "a computed Bun test name", "listed": bool(hand_cases)})
            if not hand_cases:
                unknown.append(f"{label}: {path} registers a computed Bun test name the hand list does not name")
            continue
        for parts in row["staticRows"]:
            static.add(evidence.bun_case_id(parts))

    expected = sorted(run_cases | static | hand_cases)
    for name in expected:
        kinds = set()
        if name in run_cases:
            kinds.add("run")
        if name in static:
            kinds.add("source")
        if name in hand_cases:
            kinds.add("hand")
        out["tests"].append({"name": name, "kind": "case", "evidence": _order(kinds)})

    for name in sorted(skipped_run & set(expected)):
        unknown.append(f"{name}: a Bun case reported skipped with no declared configuration")

    out["status"] = "complete" if out["tests"] and not unknown else "unknown"
    return out


def _harness_target(target, *, testlogs_dir):
    label = target["label"]
    unknown = list(target.get("unknown", []))
    mangled = evidence.mangle(label)
    report_path = testlogs_dir / f"{mangled}.txt" if testlogs_dir else None
    ran = bool(report_path and report_path.is_file())
    out = {
        "label": label,
        "runner": "target",
        "tests": [{"name": label, "kind": "target", "evidence": ["run"] if ran else ["plan"]}],
        "unknown": unknown,
    }
    out["status"] = "complete" if not unknown else "unknown"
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
          testlogs_dir, skips, skips_path, hand, commit, labels=None):
    """The inventory: one target for each plan entry, merging the static census and the run's
    evidence. The file is complete only when every target is complete and it names a target."""
    unknown = []
    mapping = None
    if labels:
        try:
            mapping = read_labels(labels)
        except evidence.Incomplete as error:
            unknown.append(str(error))
    unknown.extend(label_collisions([target["label"] for target in plan_doc["targets"]], mapping))
    cases_by_label = {answer["Label"]: answer for answer in cases}
    go_targets = [target for target in plan_doc["targets"]
                  if target.get("runner") in ("go", "go+bun") and target.get("variant")]
    if len(census) != len(go_targets):
        unknown.append(
            f"the census names {len(census)} requests but the plan has {len(go_targets)} Go targets")
    census_by_label = {}
    for target, names in zip(go_targets, census):
        census_by_label[target["label"]] = names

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
                bun = _bun_target(target, bun_rows=bun_rows, testlogs_dir=testlogs_dir, hand=hand)
                built["bun"] = bun["bun"]
                built["tests"].extend(bun["tests"])
                built["computed"].extend(bun["computed"])
                built["unknown"].extend(line for line in bun["unknown"]
                                        if "no uncached run report" not in line)
                built["status"] = "complete" if built["tests"] and not built["unknown"] else "unknown"
        elif runner == "bun":
            built = _bun_target(target, bun_rows=bun_rows, testlogs_dir=testlogs_dir, hand=hand)
        else:
            built = _harness_target(target, testlogs_dir=testlogs_dir)
        targets.append(built)

    complete = bool(targets) and not unknown and all(t["status"] == "complete" for t in targets)
    if not targets:
        unknown.append("the inventory names no target")
    return {
        "schema": SCHEMA,
        "commit": commit,
        "status": "complete" if complete else "unknown",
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
