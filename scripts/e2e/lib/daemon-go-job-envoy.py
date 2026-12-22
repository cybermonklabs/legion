#!/usr/bin/env python3
"""Apply the tested Envoy tree's database skip checker to one Job step."""

import ast
import json
import re
import subprocess
import sys
import tempfile
from pathlib import Path

TEST_RULES = {"go_test", "go_test_part"}
SKIP_REASON = re.compile(r"\s*[^\n]+\.go:\d+: (.+)")


def opt_in_tests(directory):
    """Find tests selected by ci-excluded Go targets but not by their CI peers."""
    build = directory / "BUILD.bazel"
    if not build.exists():
        return {}
    tree = ast.parse(build.read_text(), str(build))
    bindings = {target.id: statement.value for statement in tree.body
                if isinstance(statement, ast.Assign) for target in statement.targets
                if isinstance(target, ast.Name)}
    loads = [statement.value for statement in tree.body if isinstance(statement, ast.Expr)
             and isinstance(statement.value, ast.Call) and isinstance(statement.value.func, ast.Name)
             and statement.value.func.id == "load"]

    def loaded_literal(name):
        for load in loads:
            exported = {arg.value: arg.value for arg in load.args[1:] if isinstance(arg, ast.Constant)}
            exported.update({arg.arg: ast.literal_eval(arg.value) for arg in load.keywords})
            if name not in exported:
                continue
            label = ast.literal_eval(load.args[0])
            if label.startswith("//") and ":" in label:
                package, file = label[2:].split(":", 1)
                path = Path(package) / file
            elif label.startswith(":"):
                path = directory / label[1:]
            else:
                raise ValueError(f"cannot read a loaded argument list from {label}")
            if path.is_absolute() or ".." in path.parts:
                raise ValueError(f"invalid local load {label}")
            loaded = ast.parse(path.read_text(), str(path))
            for statement in loaded.body:
                if isinstance(statement, ast.Assign) and any(
                        isinstance(target, ast.Name) and target.id == exported[name] for target in statement.targets):
                    return ast.literal_eval(statement.value)
        raise ValueError(f"{build} has no literal value for {name}")

    def value(node):
        if isinstance(node, ast.Name):
            return value(bindings[node.id]) if node.id in bindings else loaded_literal(node.id)
        if isinstance(node, ast.List):
            return [value(item) for item in node.elts]
        if isinstance(node, ast.BinOp) and isinstance(node.op, ast.Add):
            return value(node.left) + value(node.right)
        if isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == "anchored":
            return "^(" + "|".join(value(node.args[0])) + ")$"
        # Dispatch API names its no-database tests with one checked-in file per test.
        if isinstance(node, ast.ListComp):
            match = re.fullmatch(r'\[(\w+)\.removeprefix\(([\'"].*?[\'"])\) for \1 in glob\((\[.*\])\)\]',
                                 ast.unparse(node))
            if match and not node.generators[0].ifs:
                prefix = ast.literal_eval(match[2])
                patterns = ast.literal_eval(match[3])
                return [path.relative_to(directory).as_posix().removeprefix(prefix)
                        for pattern in patterns for path in directory.glob(pattern)]
        return ast.literal_eval(node)

    def flags(rule):
        args = value(rule["args"]) if "args" in rule else []
        selection = {"run": "", "skip": ""}
        words = iter(args)
        for word in words:
            flag, equals, pattern = word.partition("=")
            key = flag.lstrip("-").removeprefix("test.")
            if flag.lstrip("-") in ("test.run", "test.skip"):
                selection[key] = (pattern if equals else next(words)).replace("$$", "$")
        return selection["run"], selection["skip"]

    rules = []
    for statement in tree.body:
        call = statement.value if isinstance(statement, ast.Expr) else None
        if not (isinstance(call, ast.Call) and isinstance(call.func, ast.Name) and call.func.id in TEST_RULES):
            continue
        rule = {arg.arg: arg.value for arg in call.keywords}
        if "tags" in rule and "ci-excluded" in value(rule["tags"]):
            run, skip = flags(rule)
            if not re.fullmatch(r"\^\((?:Test|Fuzz|Example)\w*(?:\|(?:Test|Fuzz|Example)\w*)*\)\$", run):
                raise ValueError(f"{value(rule['name'])} has no explicit list of opt-in tests")
            rules.append((value(rule["name"]), run, skip))
        else:
            rules.append((None, rule, None))
    if not any(label for label, _, _ in rules):
        return {}

    def selected(name, run, skip):
        return (not run or re.search(run, name)) and (not skip or not re.search(skip, name))

    opted_in = {name: f"//{directory}:{label}" for label, run, skip in rules if label
                for name in run[2:-2].split("|") if selected(name, run, skip)}
    for label, rule, _ in rules:
        if label is None:
            run, skip = flags(rule)
            opted_in = {name: target for name, target in opted_in.items() if not selected(name, run, skip)}
    return opted_in


def judge(log, module, tests):
    reasons, opt_ins, checked = {}, {}, {}
    details, opted_results, forwarded_failures = [], {}, set()
    with tempfile.TemporaryDirectory() as work:
        report = Path(work) / "checked.jsonl"
        with report.open("w") as out, log.open() as events:
            for line in events:
                event = json.loads(line)
                package, name, action = event.get("Package", ""), event.get("Test"), event.get("Action")
                if action == "fail" and not name:
                    forwarded_failures.add(package)
                if not name:
                    out.write(line)
                    continue
                if package not in opt_ins:
                    relative = package.removeprefix(module)
                    if relative and (not relative.startswith("/") or any(
                            part in ("", ".", "..") for part in relative[1:].split("/"))):
                        raise ValueError(f"not an Envoy test package: {package}")
                    opt_ins[package] = opt_in_tests(Path("packages/envoy" + relative))
                target = opt_ins[package].get(name.split("/", 1)[0])
                key = package, name
                if action == "run":
                    reasons.pop(key, None)
                elif action == "output" and (reason := SKIP_REASON.fullmatch(event["Output"].strip())):
                    reasons[key] = reason[1]
                elif action == "skip":
                    details.append({"package": package, "test": name, "target": target, "action": action,
                                    "reason": reasons.pop(key, "Go did not report a skip reason")})
                elif target and "/" not in name and action in ("pass", "fail"):
                    opted_results[key] = {"package": package, "test": name, "target": target, "action": action,
                                          "reason": ""}
                if target is None:
                    outcomes = checked.setdefault(package, set())
                    if action in ("pass", "skip", "fail"):
                        outcomes.add(action)
                    if action == "fail":
                        forwarded_failures.add(package)
                    out.write(line)

        rejected, unverified = set(), set()
        status = 0
        for package in sorted(checked):
            pattern = "|".join(name for name in tests if name not in opt_ins[package])
            if not pattern:
                raise ValueError(f"no selected tests in checked package {package}")
            # The shell reads the selection on stdin, so it may exceed the limit on an exec argument.
            result = subprocess.run(
                ["bash", "-c", 'IFS= read -r pattern; source "$0" "$@" "-run=^($pattern)\\$"',
                 "packages/envoy/scripts/database-skips.sh", "--report", str(report), "--package", package],
                input=pattern + "\n", capture_output=True, text=True, check=False,
            )
            print(result.stdout, end="", file=sys.stderr)
            print(result.stderr, end="", file=sys.stderr)
            prefix = f"SKIP {package} "
            unexpected = {(package, line.removeprefix(prefix)) for line in result.stdout.splitlines()
                          if line.startswith(prefix)}
            expected = int(bool(unexpected) or package in forwarded_failures)
            if result.returncode == expected and f"database_skips={len(unexpected)}" in result.stdout.splitlines():
                rejected.update(unexpected)
            else:
                unverified.add(package)
                # The shared checker cannot prove a pass if no test ran to completion.
                # A complete skip-only report is not an unreadable report or stale allowance.
                no_evidence = (result.returncode == 1 and checked[package] == {"skip"}
                               and f"holds no test of {package} that passed or failed" in result.stderr)
                if not no_evidence:
                    status = 1

    skipped = {(row["package"], row["test"]) for row in details}
    details.extend(row for key, row in opted_results.items() if key not in skipped)
    for row in details:
        key = row["package"], row["test"]
        row["rejected"] = key in rejected
        row["unverified"] = row["target"] is None and row["package"] in unverified
    return {"status": status, "tests": details}


if __name__ == "__main__":
    try:
        print(json.dumps(judge(Path(sys.argv[1]), sys.argv[2], json.load(sys.stdin))))
    except (OSError, ValueError, KeyError, SyntaxError, StopIteration) as error:
        sys.exit(f"Envoy database skip check: {error}")
