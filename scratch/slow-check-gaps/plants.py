"""Plants for a named slow-test approval in bazel/slow_tests.py.

Usage: python3 -I -B plants.py INPUTS_JSON NAME SLOW_TESTS_PY   (cwd: a dir whose bazel/ holds bazel_patterns.py)
Each plant prints PASS or FAIL against what the approved design must do; exit 1 if any FAIL.
"""
import contextlib
import io
import json
import os
import pathlib
import subprocess
import sys
import tempfile

inputs = json.load(open(sys.argv[1]))[sys.argv[2]]
script = pathlib.Path(sys.argv[3])
files, paths = dict(inputs["files"]), inputs["paths"]
os.environ["BAZEL"] = "/bin/false"  # no plant may start Bazel
sys.path.insert(0, str(pathlib.Path("bazel").resolve()))
import bazel_patterns as bp  # noqa: E402

HEAD = []  # the head graph's lines of the plant being checked


def query_lines(text, output="label", flags=(), **_):
    """Serve a one-label query from the plant's head graph, as Bazel would answer it for that tree;
    a checker that also asks a selector-preserving query of the native label sees the same literal record."""
    found = [line for line in HEAD if json.loads(line)["rule"]["name"] == text.strip()]
    if not found:
        raise AssertionError(f"plant queried {text!r}, which its head graph does not hold")
    return iter(found)


bp.query_lines = query_lines

ns = {"__name__": "slow_tests", "__file__": str(script)}
exec(compile(script.read_text(), str(script), "exec"), ns)
URL = "dispatch://INFRA-8473/ask/babeb8d4-4316-46c1-84b7-4004cdd5516a#b-b6"
NATIVE = "//packages/envoy/scripts:e2e_refill_native"
ARGS = ["3600", "$(rootpath //bazel/sh:harness.sh)", "packages/envoy/scripts/e2e-refill.sh", "--binaries",
        "$(rootpath :e2e_refill_binaries)", "--listener-bin", "$(rootpath //packages/envoy/cmd/listener:listener)",
        "--original-fixtures", "--scenario", "all"]


ENV = [{"key": "REFILL_LEGACY_NATS_RUNFILE", "value": "$(rlocationpath //bazel/tools:nats_server_2_14_10)"}]
DATA = ("//:bazel_pins", "//bazel/sh:harness.sh", "//bazel/tools:nats_server_2_14_10", "//packages/envoy/cmd/listener:listener",
        "//packages/envoy/scripts:e2e-refill-live.sh", "//packages/envoy/scripts:e2e-refill.sh",
        "//packages/envoy/scripts:e2e_refill_binaries", "//packages/envoy/scripts:lib/listener-rig.sh",
        "//packages/envoy/scripts:lib/nats-host.sh")  # the approved runfiles, as #15408 2382f34b pins them


def rule(label=NATIVE, size="small", timeout="eternal", tags=("manual", "deadline:3600"), shards=0, args=ARGS,
         platforms=("@platforms//cpu:aarch64", "@platforms//os:linux"), srcs=("//bazel/sh:deadline.sh",),
         kind="sh_test", data=DATA, env=ENV, env_inherit=()):
    attrs = [{"name": "size", "type": "STRING", "stringValue": size},
             {"name": "timeout", "type": "STRING", "stringValue": timeout},
             {"name": "tags", "type": "STRING_LIST", "stringListValue": list(tags)},
             {"name": "target_compatible_with", "type": "LABEL_LIST", "stringListValue": list(platforms)},
             {"name": "srcs", "type": "LABEL_LIST", "stringListValue": list(srcs)},
             {"name": "args", "type": "STRING_LIST", "stringListValue": list(args)},
             {"name": "data", "type": "LABEL_LIST", "stringListValue": list(data)},
             {"name": "shard_count", "type": "INTEGER", "intValue": shards},
             {"name": "env", "type": "STRING_DICT", "stringDictValue": list(env)},
             {"name": "env_inherit", "type": "STRING_LIST", "stringListValue": list(env_inherit)},
             {"name": "local", "type": "BOOLEAN", "booleanValue": False, "intValue": 0, "stringValue": "false"},
             {"name": "flaky", "type": "BOOLEAN", "booleanValue": False, "intValue": 0, "stringValue": "false"}]
    return json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": kind, "attribute": attrs}})


EXISTING = json.dumps({"type": "RULE", "rule": {"ruleClass": "sh_test", "name": "//control:existing_test", "attribute": [
    {"name": "size", "type": "STRING", "stringValue": "small"}, {"name": "timeout", "type": "STRING", "stringValue": "short"}]}})


class Tree(ns["Tree"]):
    def __init__(self, extra=None):
        self.commit, self.name = None, "plant"
        self.files = {**files, **(extra or {})}

    def paths(self):
        return paths

    def read(self, p):
        return self.files.get(p)


def check(head, base=(), head_rows=None):
    extra = {} if head_rows is None else {"bazel/slow-tests.tsv": files["bazel/slow-tests.tsv"] + head_rows}
    HEAD[:] = [EXISTING, *head]
    out = io.StringIO()
    with contextlib.redirect_stdout(out):
        problems = ns["check"](bp.RuleGraph([EXISTING, *head]), bp.RuleGraph([EXISTING, *base]), Tree(extra), Tree())
    return problems, out.getvalue()


failed = 0


def plant(name, ok, detail):
    global failed
    failed += not ok
    print(f"{'PASS' if ok else 'FAIL'}  {name}: {detail}")


def refused(name, head, base=(), rows=None, expect=""):
    problems, _ = check(head, base, rows)
    plant(name, bool(problems) and all(expect in p for p in problems[:1]), problems or "accepted")


def accepted(name, head, base=(), rows=None, url=False):
    problems, out = check(head, base, rows)
    plant(name, not problems and (not url or URL in out), problems or ("accepted" + (", prints the approval" if URL in out else ", prints no approval")))


accepted("P0 unchanged graph", [])
accepted("P0b new ordinary manual test at 60 s", [rule("//pkg:short_test", timeout="short", tags=("manual", "deadline:60"))])
accepted("P1 approved target, new, exact shape, no row", [rule()], url=True)
refused("P2 same shape, other label, new", [rule("//packages/envoy/scripts:e2e_refill_native_2")], expect="a new test above 60 s")
problems, _ = check([rule(), rule("//control:other_manual_test")])
plant("P3 approved + a second same-shape target", len(problems) == 1 and problems[0].startswith("//control:other_manual_test:"), problems)
refused("P4a added row `native *`", [rule()], rows=f"{NATIVE}\t*\t3600\tapproved\n", expect="bazel/slow-tests.tsv")
refused("P4b added row `native -`", [rule()], rows=f"{NATIVE}\t-\t-\tapproved\n", expect="bazel/slow-tests.tsv")
refused("P4c unrelated added row", [], rows="//pkg:go_test\tTestNew\t75\tslow\n", expect="row added after the change base")
for drift in ({"tags": ("deadline:3600",)}, {"tags": ("manual", "deadline:3600", "requires-network")}, {"shards": 2},
              {"args": [*ARGS[:-1], "restore"]}, {"platforms": ("@platforms//cpu:x86_64", "@platforms//os:linux")},
              {"size": "medium"}, {"timeout": "long"}, {"srcs": ("//pkg:other.sh",)},
              {"env": [{"key": "REFILL_LEGACY_NATS_RUNFILE", "value": "replacement"}]},
              {"env_inherit": ("REFILL_LEGACY_NATS_RUNFILE",)}):
    refused(f"P5 new approved label, drift {drift}", [rule(**drift)])
    if drift != {"timeout": "long"}:  # a lowered timeout is a tightening; see I1
        refused(f"P5' existing approved label, drift {drift}", [rule(**drift)], base=[rule()])
problems, _ = check([rule(timeout="long")], [rule()])
print(f"INFO  I1 existing approved target lowered to timeout long (a tightening, not a gap): {problems or 'accepted'}")
refused("P6 move the approved limit to another label", [rule("//pkg:replacement", tags=("manual",))], base=[rule()],
        rows=f"//pkg:replacement\t-\t-\tmoved from {NATIVE}\n")
refused("P7 rename the approved target", [rule("//packages/envoy/scripts:e2e_refill_native_v2")], base=[rule()])
wrapper = json.dumps({"type": "RULE", "rule": {"ruleClass": "sh_test", "name": "//pkg:wrapper_test", "attribute": [
    {"name": "size", "type": "STRING", "stringValue": "small"}, {"name": "timeout", "type": "STRING", "stringValue": "short"},
    {"name": "tags", "type": "STRING_LIST", "stringListValue": []},
    {"name": "data", "type": "LABEL_LIST", "stringListValue": [NATIVE]}]}})
problems, _ = check([wrapper, rule(tags=("manual", "ci-inner", "deadline:3600"))])
print(f"INFO  I2 approved target as a short wrapper's inner test (the wrapper's 60 s bounds it): {problems or 'accepted'}")
accepted("P9 approved target cut to small/short", [rule(timeout="short", tags=("manual", "deadline:60"))])

# The time check (judge), with an sh_test attempt that left only Bazel's own report.
def judge(label, secs):
    with tempfile.TemporaryDirectory() as work:
        out = subprocess.run([sys.executable, "-I", "-B", str(pathlib.Path(__file__).with_name("timeplant.py")),
                              str(script), work, str(secs), label], capture_output=True, text=True).stdout
    return int(out.rsplit("exit ", 1)[1]), out


for label, secs, want in ((NATIVE, 3599, 0), (NATIVE, 3601, 1), ("//control:other_manual_test", 60, 0),
                         ("//control:other_manual_test", 61, 1), (NATIVE + "_shard_0", 61, 1)):
    code, out = judge(label, secs)
    plant(f"T0 boundary {label} {secs} s attempt", code == want, f"exit {code}, want {want}")
code, out = judge(NATIVE, 1800)
plant("T1 approved target, 1800 s attempt", code == 0 and URL in out, f"exit {code}" + (", prints the approval" if URL in out else ""))
code, out = judge(NATIVE, 3700)
plant("T2 approved target, 3700 s attempt (over its 3600 s)", code == 1, f"exit {code}")
code, out = judge("//control:other_manual_test", 1800)
plant("T3 other target, 1800 s attempt", code == 1, f"exit {code}")
print(f"{failed} FAIL")
sys.exit(1 if failed else 0)
