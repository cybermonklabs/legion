#!/usr/bin/env python3
"""c-same's gate record at one commit: which Bazel target of the api package runs the gate test
(api_test's shard that holds it, unless api_test's -test.skip names the test, or the go_test_part
whose -test.run names it), that target's tags as its BUILD text evaluates, whether targets.py's group
route leaves the target out (left_out(tags, "group")), and, given a bazel test.log of that target,
the test's --- PASS line. api_test's shard is the one shard-of.py, beside this script, deals the
gate to (rules_go's testsInShard over the race binary's list).

usage: gate-record.py <checkout> [test.log]
Exit 0 where the record passes (a target that the group route keeps, whose filter selects the test,
and, with a log, its pass line); 1 where it fails; 2 where BUILD.bazel gives no value for an attribute
the record reads, which stderr's last line names.
"""
import ast
import importlib.util
import re
import subprocess
import sys
from pathlib import Path

GATE = "TestTheLandingIssuePartsAnswerAsTheReadWithNoForm"
checkout = Path(sys.argv[1])
log = Path(sys.argv[2]) if len(sys.argv) > 2 else None
package = checkout / "packages/envoy/internal/dispatch/api"


def anchored(names):
    return "^(" + "|".join(names) + ")$$"


def glob(include, exclude=(), **kwargs):
    found = {path for pattern in include for path in package.glob(pattern) if path.is_file()}
    return sorted(str(path.relative_to(package)) for path in found if not any(path.match(e) for e in exclude))


def unreadable(message):
    print(f"gate-record.py: {message}", file=sys.stderr)
    sys.exit(2)


# The record evaluates only the attributes it reads of these rules and the top-level assignments
# those attributes name. A symbol BUILD.bazel loads or defines for anything else (another rule, an
# env, data, images) is never looked up, so a load() the record does not know cannot stop it.
RULE_KINDS = ("go_test", "go_test_part")
values = {"glob": glob, "anchored": anchored}
# Older heads list NO_DATABASE in test_groups.bzl; newer ones glob no_database_tests/ in BUILD.bazel.
if (package / "test_groups.bzl").exists():
    groups = {}
    exec(compile((package / "test_groups.bzl").read_text(), "test_groups.bzl", "exec"), groups)
    values["NO_DATABASE"] = groups["NO_DATABASE"]
build = ast.parse((package / "BUILD.bazel").read_text(), "BUILD.bazel")
assigned, bindings, loaded, calls = {}, {}, {}, []
for statement in build.body:
    targets_of = statement.targets if isinstance(statement, ast.Assign) else [statement.target] if isinstance(statement, (ast.AugAssign, ast.AnnAssign)) else []
    for node in (name for target in targets_of for name in ast.walk(target)):
        if isinstance(node, ast.Name):
            bindings[node.id] = bindings.get(node.id, 0) + 1
    if isinstance(statement, ast.Assign) and len(statement.targets) == 1 and isinstance(statement.targets[0], ast.Name):
        assigned[statement.targets[0].id] = statement.value
    elif isinstance(statement, ast.Expr) and isinstance(statement.value, ast.Call) and isinstance(statement.value.func, ast.Name):
        call = statement.value
        if call.func.id == "load" and call.args and isinstance(call.args[0], ast.Constant):
            for symbol in call.args[1:]:
                if isinstance(symbol, ast.Constant):
                    loaded[symbol.value] = call.args[0].value
            for keyword in call.keywords:
                loaded[keyword.arg] = call.args[0].value
        elif call.func.id in RULE_KINDS:
            calls.append(call)
hidden = [node.lineno for node in ast.walk(build) if isinstance(node, ast.Call) and isinstance(node.func, ast.Name)
          and node.func.id in RULE_KINDS and not any(node is call for call in calls)]
if hidden:
    unreadable(f"BUILD.bazel:{hidden[0]} calls {' or '.join(RULE_KINDS)} other than as a top-level statement, which the record does not read")
evaluating, evaluated = set(), set()


def value_of(node, what):
    for name in sorted({n.id for n in ast.walk(node) if isinstance(n, ast.Name)} & assigned.keys() - evaluated):
        if bindings[name] > 1:
            unreadable(f"{what} reads {name}, which BUILD.bazel binds more than once")
        if name in evaluating:
            unreadable(f"{what} reads {name}, whose value reads itself")
        evaluating.add(name)
        values[name] = value_of(assigned[name], name)
        evaluating.discard(name)
        evaluated.add(name)
    try:
        return eval(compile(ast.Expression(node), "BUILD.bazel", "eval"), values)
    except NameError as error:
        source = f", which BUILD.bazel loads from {loaded[error.name]}" if error.name in loaded else ""
        unreadable(f"{what} reads {error.name}{source}, a value the record cannot evaluate")


class Rule:
    def __init__(self, call):
        self.kind = call.func.id
        self.where = f"{self.kind} at BUILD.bazel:{call.lineno}"
        if any(keyword.arg is None for keyword in call.keywords):
            unreadable(f"{self.where} takes **kwargs, whose attributes the record cannot read")
        self.nodes = {keyword.arg: keyword.value for keyword in call.keywords}
        self.read = {}

    def get(self, attribute, default=None):
        if attribute not in self.nodes:
            return default
        if attribute not in self.read:
            self.read[attribute] = value_of(self.nodes[attribute], f"{self.where}, its {attribute}")
        return self.read[attribute]


rules = {}
for call in calls:
    rule = Rule(call)
    rules[rule.get("name", f"<{rule.kind}>")] = rule

spec = importlib.util.spec_from_file_location("targets", checkout / ".github/scripts/ci-targets/targets.py")
targets = importlib.util.module_from_spec(spec)
spec.loader.exec_module(targets)


def flag(args, name):
    for index, value in enumerate(args or []):
        if value == name and index + 1 < len(args):
            return args[index + 1].replace("$$", "$")
    return None


def selects(pattern):
    return pattern is not None and re.search(pattern, GATE) is not None


runner = None
for name, rule in rules.items():
    if rule.kind == "go_test_part" and selects(flag(rule.get("args"), "-test.run")):
        runner = (name, f"-test.run {flag(rule.get('args'), '-test.run')[:120]}… selects it")
api = rules["api_test"]
skip = flag(api.get("args"), "-test.skip")
if runner is None:
    skipped = selects(skip)
    runner = ("api_test", f"-test.skip {'names' if skipped else 'does not name'} it")
name, filter_text = runner
rule = rules[name]
tags = rule.get("tags", api.get("tags", [])) if rule.kind == "go_test_part" else api.get("tags", [])
on_api = name == "api_test"
shards = api.get("shards")
if on_api and shards:
    model = subprocess.run([sys.executable, str(Path(__file__).with_name("shard-of.py")), str(package), str(shards), GATE],
                           capture_output=True, text=True, check=True).stdout
    place = re.search(rf"^SHARD-OF {GATE} index=(\d+) shard=(\d+) target=(\w+)$", model, re.M)
    total = re.search(r"^SHARD-OF tests=(\d+)", model, re.M)[1]
    name = place[3]
    filter_text += f"; shard {place[2]} of {shards} deals it (index {place[1]} of the race binary's {total} tests, shard-of.py)"
dropped = targets.left_out(tags, "group")
print(f"GATE-RECORD target //packages/envoy/internal/dispatch/api:{name}")
print(f"GATE-RECORD tags {tags}")
print(f"GATE-RECORD group route: {'leaves it out: ' + dropped if dropped else 'keeps it'} (targets.left_out(tags, 'group'))")
print(f"GATE-RECORD filter: {filter_text}")
failures = []
if dropped:
    failures.append(f"the group route leaves the target out ({dropped})")
if on_api and selects(skip):
    failures.append("api_test's -test.skip names the gate, and no part's -test.run does")
if log is not None:
    # -test.v=test2json (rules_go's GO_TEST_WRAP_TESTV) frames each event line with a leading \x16.
    lines = [line.replace("\x16", "").strip() for line in log.read_text(errors="replace").splitlines()]
    passes = [line for line in lines if line.startswith(f"--- PASS: {GATE} ")]
    runs = [line for line in lines if line == f"=== RUN   {GATE}"]
    print(f"GATE-RECORD log {log}: {len(runs)} RUN line(s); pass line: {passes[0] if passes else 'none'}")
    if not passes:
        failures.append("the target's test.log holds no --- PASS line of the gate")
if failures:
    print("GATE-RECORD FAIL: " + "; ".join(failures))
    sys.exit(1)
print("GATE-RECORD PASS")
