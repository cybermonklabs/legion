"""Two-change probe: a target-move row parked on a label spelling, then claimed by a new target.

Usage: python3 -I -B respell.py INPUTS_JSON NAME SLOW_TESTS_PY   (cwd: dir whose bazel/ holds bazel_patterns.py)
"""
import contextlib
import io
import json
import pathlib
import sys

inputs = json.load(open(sys.argv[1]))[sys.argv[2]]
script = pathlib.Path(sys.argv[3])
files, paths = dict(inputs["files"]), inputs["paths"]
sys.path.insert(0, str(pathlib.Path("bazel").resolve()))
import bazel_patterns as bp  # noqa: E402

ns = {"__name__": "slow_tests", "__file__": str(script)}
exec(compile(script.read_text(), str(script), "exec"), ns)


def rule(label, size="small", timeout="eternal"):
    return json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": "sh_test", "attribute": [
        {"name": "size", "type": "STRING", "stringValue": size}, {"name": "timeout", "type": "STRING", "stringValue": timeout},
        {"name": "tags", "type": "STRING_LIST", "stringListValue": []}]}})


class Tree(ns["Tree"]):
    def __init__(self, rows):
        self.commit, self.name = None, "probe"
        self.files = {**files, "bazel/slow-tests.tsv": files["bazel/slow-tests.tsv"] + rows}

    def paths(self):
        return paths

    def read(self, p):
        return self.files.get(p)


def check(head, base, head_rows, base_rows):
    with contextlib.redirect_stdout(io.StringIO()):
        return ns["check"](bp.RuleGraph(head), bp.RuleGraph(base), Tree(head_rows), Tree(base_rows))


keep = rule("//control:existing_test", timeout="short")
parked = "//pkg:sub/second\t-\t-\tmoved from //pkg:old_slow\n"
print("change 1 (remove //pkg:old_slow, park its limit on //pkg:sub/second):",
      check([keep], [keep, rule("//pkg:old_slow")], parked, ""))
print("change 2 (add //pkg/sub:second, row respelled):",
      check([keep, rule("//pkg/sub:second")], [keep], "//pkg/sub:second\t-\t-\tmoved from //pkg:old_slow\n", parked))
print("control  (add //pkg/sub:second, row not respelled):",
      check([keep, rule("//pkg/sub:second")], [keep], parked, parked))
