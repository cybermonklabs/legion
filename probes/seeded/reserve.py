#!/usr/bin/env python3
"""reserve.py TREE gate|N|limit|unlimit: change the large steps' rules in a scratch tree.

gate: each large step also reads a gate's file, so that it comes after the queue and runs again for each salt.
N: each large step reserves N CPUs; the memory stays.
limit, unlimit: the seeds' go sees one CPU, or all of them.
"""
import re
import sys

tree, what = sys.argv[1:]
SEED = "bazel/go/module_seed.bzl"
HOOKED = "packages/envoy/scripts/hooked_binaries.bzl"
PARSERS = "packages/pi-legion/scripts/skill-scenarios/served-parsers.bzl"
GATE = '        "_gate": attr.label(default = "//probes/seeded/queue:gate_%s", allow_single_file = True),\n'


def edit(path, changes):
    text = open(f"{tree}/{path}").read()
    for old, new in changes:
        if text.count(old) != 1:
            sys.exit(f"{path}: {text.count(old)} of {old!r}, not one")
        text = text.replace(old, new)
    open(f"{tree}/{path}", "w").write(text)


LIMIT = "\nset -euo pipefail\nroot=$PWD\ngo=$(readlink -f \"$1\")\n"
if what == "gate":
    edit(SEED, [("            [listing, module_files, ctx.file._proxy,", "            [ctx.file._gate, listing, module_files, ctx.file._proxy,"),
                ('        "_go_work": attr.label(', GATE % "a" + '        "_go_work": attr.label(')])
    edit(HOOKED, [("            [listing, ctx.file.seed, ctx.file._proxy,", "            [ctx.file._gate, listing, ctx.file.seed, ctx.file._proxy,"),
                  ('        "_jq": attr.label(', GATE % "b" + '        "_jq": attr.label(')])
    edit(PARSERS, [("            [plan, go_listing, ctx.file._proxy,", "            [ctx.file._gate, plan, go_listing, ctx.file._proxy,"),
                   ('    "_install_inputs": attr.label(', GATE.lstrip(" ").replace('"_gate"', '    "_gate"', 1) % "b" + '    "_install_inputs": attr.label(')])
elif what == "limit":
    edit(SEED, [(LIMIT, LIMIT + "export GOMAXPROCS=1\n")])
elif what == "unlimit":
    edit(SEED, [(LIMIT + "export GOMAXPROCS=1\n", LIMIT)])
else:
    for path in (SEED, HOOKED, PARSERS):
        text = open(f"{tree}/{path}").read()
        text, count = re.subn(r'\{"cpu": \d+, "memory": (\d+)\}', '{"cpu": %d, "memory": \\1}' % int(what), text)
        if count != 1:
            sys.exit(f"{path}: {count} reservations, not one")
        open(f"{tree}/{path}", "w").write(text)
