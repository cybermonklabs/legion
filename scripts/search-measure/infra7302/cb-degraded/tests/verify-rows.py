#!/usr/bin/env python3
import csv
import json
import re
import sys
from collections import defaultdict
from pathlib import Path


def table(path, columns):
    rows = list(csv.reader(path.read_text().splitlines(), delimiter="\t"))
    if not rows or any(len(row) != columns or not all(row) for row in rows):
        raise ValueError(f"{path}: expected {columns} nonempty tab-separated columns")
    return rows


def logs(directory):
    result = {}
    frame = re.compile(r"^===\s+(RUN|CONT|NAME|PAUSE)\s+(\S+)")
    end = re.compile(r"^\s*--- (PASS|FAIL|SKIP): (\S+) \(")
    for log in sorted(directory.glob("api_test*/test.log")):
        current = None
        for number, original in enumerate(log.read_text(errors="replace").splitlines(), 1):
            line = original.replace("\x16", "").replace("\r", "")
            match = frame.match(line)
            if match:
                current = match[2]
                entry = result.setdefault(current, {"run": [], "end": [], "output": []})
                if match[1] == "RUN":
                    entry["run"].append(str(log))
                continue
            match = end.match(line)
            if match:
                result.setdefault(match[2], {"run": [], "end": [], "output": []})["end"].append((match[1], str(log), number))
                continue
            if current:
                result[current]["output"].append((str(log), number, line))
    return result


def status(entry, wanted):
    return len(entry["run"]) == 1 and len(entry["end"]) == 1 and entry["end"][0][0] == wanted


def main():
    if len(sys.argv) != 4:
        raise ValueError("usage: verify-rows.py <out directory> <head> <harness directory>")
    out, head, here = Path(sys.argv[1]), sys.argv[2], Path(sys.argv[3])
    if not re.fullmatch(r"[0-9a-f]{40}", head):
        raise ValueError("head must be a 40-hex commit")
    names = [row[0] for row in table(here / "names.txt", 2)]
    controls = table(here / "controls.tsv", 5)
    witnesses = table(here / "rows.tsv", 4)
    patches = list(dict.fromkeys(row[0] for row in controls))
    if len(names) != 7 or len(set(names)) != 7:
        raise ValueError("names.txt must select the seven distinct behavior tests")
    if set(patches) != {row[0] for row in witnesses}:
        raise ValueError("every behavior patch needs prescribed rows, and vice versa")
    if any(row[3] not in names for row in controls):
        raise ValueError("control names an unselected test")
    labels = (out / "targets.txt").read_text().splitlines()
    if not labels or len(set(labels)) != len(labels):
        raise ValueError("targets.txt must name every distinct queried API shard")
    steps = defaultdict(list)
    for row in table(out / "steps.tsv", 3):
        if row[1].startswith("exit "):
            steps[row[0]].append(int(row[1][5:]))
    errors, evidence = [], []

    def require(condition, message):
        if not condition:
            errors.append(message)

    positive = logs(out / "positive")
    for name in names:
        require(name in positive and status(positive[name], "PASS"), f"positive: {name} needs its own single RUN and PASS")
    for name, entry in positive.items():
        if name.split("/")[0] in names:
            require(status(entry, "PASS"), f"positive: {name} is missing, duplicated, skipped or failed")
    require(steps["deal"] == [0], "the test-to-shard deal did not succeed exactly once")
    assertion = re.compile(r"_test[.]go:[0-9]+: ")
    behavior = re.compile(
        r"_test[.]go:[0-9]+: (?:"
        r"a (?:document|comment|document\+comment) search of .*(?:answered|record holds|pass ended|started|beside the holder)|"
        r"the (?:record holds degraded|abandoned search|unmarked record|counter envoy_dispatch_search_degraded_total|degraded counter has no series|search took no fallback of \"(?:FFAR|FNEAR)\", attempt 1)|"
        r"[0-9]+ count passes ended while [0-9]+ searches ran beside the search that holds the place|"
        r"SearchIndexesReady answered (?:true|false), <nil>, want (?:true|false))"
    )
    for patch in patches:
        stem = "control-" + Path(patch).stem
        directory = out / stem
        require(len(steps[stem]) == 1 and steps[stem][0] != 0, f"{stem}: missing or successful raw command exit")
        raw = (directory / "raw.exit").read_text().strip()
        require(raw.isdecimal() and int(raw) != 0, f"{stem}: mutation raw.exit must preserve a failing command")
        require(steps[stem] == [int(raw)] if raw.isdecimal() else False, f"{stem}: step exit differs from mutation raw.exit")
        require((directory / "restore.exit").read_text().strip() == "0", f"{stem}: source restoration failed")
        commit = (directory / "mutation.commit").read_text().strip()
        tree = (directory / "mutation.tree").read_text().strip()
        obj = (directory / "mutation.commit-object.txt").read_text()
        require(bool(re.fullmatch(r"[0-9a-f]{40}", commit)) and commit != head, f"{stem}: no distinct local commit")
        require(obj.startswith(f"tree {tree}\nparent {head}\n"), f"{stem}: mutant is not a direct child of the pinned head")
        require((directory / "mutation.pack").stat().st_size > 0 and (directory / "mutation.diff").stat().st_size > 0,
                f"{stem}: missing recoverable local commit source")
        require(raw == "3", f"{stem}: expected Bazel's test-failure exit 3, not a build/provision failure ({raw})")
        mutated = logs(directory)
        command_log = (out / (stem + ".log")).read_text(errors="replace")
        for label in labels:
            target = label.rsplit(":", 1)[1]
            target_log = directory / target / "test.log"
            listed = directory / target / "test.outputs" / "shard-tests.txt"
            require(target_log.is_file() and listed.is_file(), f"{stem}: {target} lacks a test log or shard census")
            statuses = re.findall(r"(?m)^" + re.escape(label) + r"\s+(?:\(cached\)\s+)?(PASSED|FAILED)\b", command_log)
            require(len(statuses) == 1, f"{stem}: {target} has no unique completed Bazel status")
            if statuses == ["FAILED"] and target_log.is_file() and listed.is_file():
                selected = set(listed.read_text().splitlines()).intersection(names)
                failed = any(status(entry, "FAIL") and entry["end"][0][1] == str(target_log) for entry in mutated.values())
                empty = not selected and re.search(r"holds no test of [^\s]+ that passed or failed", target_log.read_text(errors="replace"))
                require(failed or empty, f"{stem}: {target} failed for neither a named assertion nor an empty shard")
        for label in labels:
            target = label.rsplit(":", 1)[1]
            target_log = directory / target / "test.log"
            if not target_log.is_file():
                continue
            text = target_log.read_text(errors="replace")
            require(not re.search(r"(?m)^.*(?:case cap:|database_skips=[1-9]|panic: test timed out)", text),
                    f"{stem}: {target} contains a cap, database skip or watchdog failure")
        for name in names:
            entry = mutated.get(name)
            require(entry is not None and len(entry["run"]) == 1 and len(entry["end"]) == 1 and entry["end"][0][0] in {"PASS", "FAIL"},
                    f"{stem}: {name} did not run and finish exactly once")
        for name, entry in mutated.items():
            root = name.split("/")[0]
            require(root in names, f"{stem}: unexpected test {name}")
            require(len(entry["end"]) == 1 and entry["end"][0][0] != "SKIP", f"{stem}: missing/duplicate/skipped result for {name}")
            if status(entry, "FAIL"):
                descendants = [other for other in mutated if other.startswith(name + "/") and status(mutated[other], "FAIL")]
                own_assertions = [line for _, _, line in entry["output"] if assertion.search(line)]
                require(bool(descendants) or any(behavior.search(line) for line in own_assertions),
                        f"{stem}: {name} failed without a behavior assertion; compile/provision/watchdog failure is not a control")
                require(all(behavior.search(line) for line in own_assertions),
                        f"{stem}: {name} also has an unrelated assertion failure")
        for log in directory.glob("api_test*/test.log"):
            text = log.read_text(errors="replace")
            require(not re.search(r"(?m)^(?:panic:|fatal error:|WARNING: DATA RACE|.*\[build failed\])", text),
                    f"{stem}: panic, race or build failure in {log}")
        for selected_patch, row_pattern, count, expression in witnesses:
            if selected_patch != patch:
                continue
            pattern, expected = re.compile(row_pattern), int(count)
            candidates = sorted(name for name in positive if pattern.fullmatch(name))
            require(len(candidates) == expected, f"{stem}: positive row selector {row_pattern} matched {len(candidates)}, want {expected}")
            for name in candidates:
                require(status(positive[name], "PASS"), f"{stem}: witness {name} has no positive PASS")
                entry = mutated.get(name)
                matches = [] if entry is None else [
                    {"log": log, "line": number, "assertion": text}
                    for log, number, text in entry["output"] if re.search(expression, text)
                ]
                held = entry is not None and status(entry, "FAIL") and bool(matches)
                require(held, f"{stem}: {name} lacks its own FAIL and prescribed assertion /{expression}/")
                evidence.append({"patch": patch, "commit": commit, "test": name, "held": held, "assertions": matches})
    (out / "rows.json").write_text(json.dumps({"head": head, "errors": errors, "witnesses": evidence}, indent=2) + "\n")
    with (out / "rows.md").open("w") as report:
        report.write(f"# cb-degraded behavior rows at {head}\n\n")
        for row in evidence:
            report.write(f"- {'caught' if row['held'] else 'FAIL'}: `{row['patch']}`, local commit `{row['commit']}`, `{row['test']}`\n")
            for match in row["assertions"]:
                report.write(f"  - `{match['log']}:{match['line']}`: {match['assertion'].strip()}\n")
        report.write("\n" + ("Verdict: FAIL\n" if errors else "Verdict: every prescribed behavior row caught its mutation.\n"))
        for error in errors:
            report.write(f"- {error}\n")
    print((out / "rows.md").read_text(), end="")
    return 1 if errors else 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, KeyError) as error:
        print(f"cb-degraded row evidence is incomplete: {error}", file=sys.stderr)
        sys.exit(2)
