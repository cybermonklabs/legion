"""Replay of dispatch://INFRA-8473/artifact/watch-slow-check-9cfd531a-json@v1's reproducer.

Usage: python3 -I -B replay.py INPUTS_JSON NAME   (run with cwd = the export dir of NAME, which holds
bazel/bazel_patterns.py of that commit). The reproducer's body is kept; only the record is
synthesized from #15408's size_ratchet.py constants, because H (ea461860) is not on GitHub.
"""
import json
import pathlib
import sys

inputs = json.load(open(sys.argv[1]))[sys.argv[2]]
files, paths = inputs["files"], inputs["paths"]
assert len(paths) == 18 and len(files) == 21, (len(paths), len(files))

LABEL = "//packages/envoy/scripts:e2e_refill_native"
ARGS = ["3600", "$(rootpath //bazel/sh:harness.sh)", "packages/envoy/scripts/e2e-refill.sh", "--binaries",
        "$(rootpath :e2e_refill_binaries)", "--listener-bin", "$(rootpath //packages/envoy/cmd/listener:listener)",
        "--original-fixtures", "--scenario", "all"]


def record(label=LABEL, size="small", timeout="eternal", tags=("manual", "deadline:3600"), shards=0):
    attrs = [
        {"name": "size", "type": "STRING", "stringValue": size, "explicitlySpecified": True},
        {"name": "timeout", "type": "STRING", "stringValue": timeout, "explicitlySpecified": True},
        {"name": "tags", "type": "STRING_LIST", "stringListValue": list(tags), "explicitlySpecified": True},
        {"name": "target_compatible_with", "type": "LABEL_LIST",
         "stringListValue": ["@platforms//cpu:aarch64", "@platforms//os:linux"], "explicitlySpecified": True},
        {"name": "srcs", "type": "LABEL_LIST", "stringListValue": ["//bazel/sh:deadline.sh"], "explicitlySpecified": True},
        {"name": "args", "type": "STRING_LIST", "stringListValue": ARGS, "explicitlySpecified": True},
        {"name": "shard_count", "type": "INTEGER", "intValue": shards},
        {"name": "env", "type": "STRING_DICT", "stringDictValue": [
            {"key": "REFILL_LEGACY_NATS_RUNFILE", "value": "$(rlocationpath //bazel/tools:nats_server_2_14_10)"}],
         "explicitlySpecified": True},
        {"name": "env_inherit", "type": "STRING_LIST", "stringListValue": []},
    ]
    return json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": "sh_test", "attribute": attrs,
                                                "ruleInput": ["//bazel/sh:deadline.sh"]}})


raw = record()
# ---- the reproducer, as recorded (reproducer_sha256 afb3664b...), from here on ----
sys.path.insert(0, str(pathlib.Path('bazel').resolve()))
import bazel_patterns as bp  # noqa: E402
assert pathlib.Path(bp.__file__).read_text() == files['bazel/bazel_patterns.py']
ns = {'__name__': 'slow_tests', '__file__': 'bazel/slow_tests.py'}
exec(compile(files['bazel/slow_tests.py'], 'bazel/slow_tests.py', 'exec'), ns)


class Tree(ns['Tree']):
    def paths(self):
        return paths

    def read(self, p):
        return files.get(p)


tree = Tree(); base = '//control:existing_test'; rec = json.loads(raw); label = rec['rule']['name']
other = {'type': 'RULE', 'rule': {'ruleClass': 'sh_test', 'name': base, 'attribute': [
    {'name': 'size', 'type': 'STRING', 'stringValue': 'small'}, {'name': 'timeout', 'type': 'STRING', 'stringValue': 'short'}]}}


def graph(*more):
    return bp.RuleGraph([json.dumps(other), *more])


def check(r):
    return ns['check'](graph(r), graph(), tree, tree)


errs = []; caps = ns['timeout_caps'](tree, errs); print('caps', caps, errs, 'wf', len(paths) - 1)
assert not errs and caps == [60, 300, 900, 4200]
wrong = json.loads(raw); wrong['rule']['name'] = '//control:other_manual_test'; reject = check(json.dumps(wrong))
print('unrelated', reject); assert len(reject) == 1 and 'a new test above 60 s' in reject[0]
assert ns['check'](graph(), graph(), tree, tree) == []; print('unchanged accepted')
short = json.loads(raw)
for a in short['rule']['attribute']:
    if a['name'] == 'timeout':
        a['stringValue'] = 'short'
    if a['name'] == 'tags':
        a['stringListValue'] = ['manual', 'deadline:60']
assert check(json.dumps(short)) == []; print('ordinary short accepted')
print('public', ns['public_tests'](graph(raw))); result = check(raw); print('observed', result)
assert len(result) == 1 and result[0].startswith(label + ': a new test above 60 s (small, eternal, 4200 s)')
print('exact additional refusal reproduced')
