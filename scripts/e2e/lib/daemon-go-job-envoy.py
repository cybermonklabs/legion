#!/usr/bin/env python3
"""Apply Envoy's database skip policy to one Job step."""

import json
import re
import subprocess
import sys
import tempfile
from pathlib import Path

TOOLS = Path(__file__).resolve().parents[3]
sys.path[:0] = [str(TOOLS / "bazel/go"), str(TOOLS / "bazel")]
import go_name_lists
from bazel_patterns import QueryFailed, RuleGraph, flag_value

CHECKER = Path("packages/envoy/scripts/database-skips.sh")
SKIP_REASON = re.compile(r"\s*[^\n]+\.go:\d+: (.+)")


def skip_table(text):
    """The EXPECTED_SKIPS lines of the tested tree, in the form this tree's checker reads, and the
    test names they allow by package.

    A tree from before each line was a JSON array holds the test as a bare word. A line in neither
    form stays as it is, and the checker refuses it by name."""
    policy = re.search(r"(?m)^EXPECTED_SKIPS='([^']*)'", text)
    if policy is None:
        raise ValueError(f"{CHECKER} has no EXPECTED_SKIPS table")
    lines, allowances = [], {}
    for line in policy[1].splitlines():
        fields = [] if line.startswith("[") else line.split(maxsplit=2)
        if len(fields) == 3 and fields[1].startswith(("Test", "Fuzz", "Example")):
            line = json.dumps(fields)
        lines.append(line)
        try:
            package, name, _ = json.loads(line)
            allowances.setdefault(package, set()).add(name)
        except (TypeError, ValueError):
            continue
    return "\n".join(lines) + "\n", allowances


def target_selection(directory, names, allowances, whole):
    """Read public selectors and find allowance rows outside the Job's build."""
    if not any((directory / filename).is_file() for filename in ("BUILD.bazel", "BUILD")):
        return {}, set()
    graph = RuleGraph.load(pattern=f"//{directory}:*", startup_flags=("--batch",))
    tests = go_name_lists.go_tests(graph=graph)
    if go_name_lists.problems:
        raise ValueError("; ".join(go_name_lists.problems))
    candidates = names | allowances if whole else names
    opted_in, ci, builds = {}, set(), set()
    for label, test in sorted(tests.items()):
        if test.package != str(directory):
            continue
        if not test.opt_in:
            builds.add((test.package, test.build[0], test.race))

        if test.tag is not None:
            continue
        run, skip = (flag_value(test.args, f"-test.{option}") for option in ("run", "skip"))
        selected = go_name_lists.select_go_names(candidates, run, skip)
        if test.opt_in:
            for name in selected:
                opted_in.setdefault(name, label)
        else:
            ci.update(selected)
    opted_in = {name: label for name, label in opted_in.items() if name not in ci}
    excluded = set(opted_in)
    # A row can name a subtest, and the binaries and the run list the tests above one alone.
    absent = {name for name in allowances - excluded if name.partition("/")[0] not in names}
    if whole and absent and builds:
        declared = set().union(*go_name_lists.built_tests(builds).values())
        excluded.update(name for name in absent if name.partition("/")[0] in declared)
    return opted_in, excluded


def check_report(report, directory, package, selected, excluded, whole):
    selection = directory / "selection"
    args = []
    if whole and excluded:
        selection.write_text("\n".join(sorted(excluded)) + "\n")
        args = ["--excluded", str(selection)]
    elif not whole:
        if not selected:
            raise ValueError(f"no selected tests in checked package {package}")
        selection.write_text("\n".join(sorted(selected)) + "\n")
        args = ["--selected", str(selection)]
    result = directory / "result.json"
    result.unlink(missing_ok=True)
    subprocess.run(
        ["bash", str(TOOLS / CHECKER), "--report", str(report), "--package", package,
         *args, "--expected-skips", str(directory / "allowances"), "--result", str(result)],
        stdout=sys.stderr, check=False,
    )
    decision = json.loads(result.read_text())
    if decision["state"] not in {"complete", "no-completed-tests", "error"}:
        raise ValueError(f"unknown database skip check state for {package}")
    if not isinstance(decision["rejected"], list) or not all(isinstance(name, str) for name in decision["rejected"]):
        raise ValueError(f"invalid rejected skip names for {package}")
    return decision


def judge(log, module, tests, whole):
    reasons, opt_ins, excluded, checked = {}, {}, {}, set()
    details, opted_results = [], {}
    with tempfile.TemporaryDirectory() as temp:
        directory = Path(temp)
        report = directory / "checked.jsonl"
        table, allowances = skip_table(CHECKER.read_text())
        (directory / "allowances").write_text(table)
        with report.open("w") as out, log.open() as events:
            for line in events:
                event = json.loads(line)
                package, name, action = event.get("Package", ""), event.get("Test"), event.get("Action")
                if not name:
                    out.write(line)
                    continue
                if package not in opt_ins:
                    relative = package.removeprefix(module)
                    if relative and (not relative.startswith("/") or any(
                            part in ("", ".", "..") for part in relative[1:].split("/"))):
                        raise ValueError(f"not an Envoy test package: {package}")
                    opt_ins[package], excluded[package] = target_selection(
                        Path("packages/envoy" + relative), tests, allowances.get(package, set()), whole,
                    )
                target = opt_ins[package].get(name.split("/", 1)[0])
                key = package, name
                if action == "run":
                    reasons.pop(key, None)
                elif action == "output" and (reason := SKIP_REASON.fullmatch(event["Output"].strip())):
                    reasons[key] = reason[1]
                elif action == "skip":
                    details.append({"package": package, "test": name, "target": target,
                                    "reason": reasons.pop(key, "Go did not report a skip reason")})
                elif target and "/" not in name and action in ("pass", "fail"):
                    opted_results[key] = {"package": package, "test": name, "target": target,
                                          "reason": "", "disposition": "opt-in"}
                if target is None:
                    checked.add(package)
                    out.write(line)

        decisions = {
            package: check_report(report, directory, package, tests - opt_ins[package].keys(),
                                  excluded[package], whole)
            for package in sorted(checked)
        }

    skipped = set()
    rejected = {pkg: set(check["rejected"]) for pkg, check in decisions.items()}
    status = int(any(check["state"] == "error" for check in decisions.values()))
    for row in details:
        package, name = row["package"], row["test"]
        skipped.add((package, name))
        if row["target"]:
            row["disposition"] = "opt-in-skip"
            if not whole and "/" not in name:
                status = 1
        elif decisions[package]["state"] != "complete":
            row["disposition"] = "unverified"
        else:
            row["disposition"] = "rejected" if name in rejected[package] else "allowed"
    details.extend(row for key, row in opted_results.items() if key not in skipped)
    return {"status": status, "tests": details}


if __name__ == "__main__":
    try:
        print(json.dumps(judge(Path(sys.argv[1]), sys.argv[2], set(json.load(sys.stdin)), sys.argv[3] == "whole")))
    except (OSError, ValueError, KeyError, QueryFailed) as error:
        sys.exit(f"Envoy database skip check: {error}")
