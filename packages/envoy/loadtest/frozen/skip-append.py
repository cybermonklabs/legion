#!/usr/bin/env python3
"""skip-append.py <test> < BUILD.bazel > new BUILD.bazel: the go_test's skip list with <test> added at
its end. The file must hold one "-test.skip" element, in the args list of a go_test call, and that
list must be exactly "-test.skip" and one anchored(<list expression>) value, each on its own line;
the value becomes anchored(<list expression> + ["<test>"]) and nothing else changes. Exit 3, with the
reason on stderr, for any other form."""
import re
import sys

from buildfile import scan

SKIP = re.compile(r"""\s*"-test\.skip",\s*(#.*)?\n?""")
VALUE = re.compile(r"(\s*)anchored\((.*)\),(\s*(?:#.*)?\n?)")
CLOSE = re.compile(r"\s*\]")


def refuse(why):
    sys.stderr.write(why + "\n")
    sys.exit(3)


test = sys.argv[1] if len(sys.argv) == 2 else refuse("usage: skip-append.py <test> < BUILD.bazel")
if not re.fullmatch(r"\w+", test):
    refuse(f"{test!r} is no test name")
lines = sys.stdin.read().splitlines(keepends=True)
stack, skips = [], []
for n, line in enumerate(lines):
    if SKIP.fullmatch(line):
        skips.append((n, list(stack)))
    if not scan(line, stack):
        refuse(f"line {n + 1}: a bracket closes one it did not open")
if len(skips) != 1:
    refuse(f"the file holds {len(skips)} \"-test.skip\" elements, not one")
n, at = skips[0]
if len(at) < 2 or at[-1] != ("[", "args") or at[-2] != ("(", "go_test"):
    refuse(f"line {n + 1}: \"-test.skip\" is not in the args list of a go_test call")
value = VALUE.fullmatch(lines[n + 1]) if n + 1 < len(lines) else None
inner = []
if not value or not scan(value.group(2), inner) or inner:
    refuse(f"line {n + 2}: the value after \"-test.skip\" is not one anchored(<list expression>) on its line")
if n + 2 >= len(lines) or not CLOSE.match(lines[n + 2]):
    refuse(f"line {n + 3}: the args list holds more than \"-test.skip\" and its one anchored value")
if not n or not re.search(r"args\s*=\s*\[\s*(#.*)?$", lines[n - 1].rstrip("\n")):
    refuse(f"line {n + 1}: the args list holds something before \"-test.skip\"")
indent, expr, trail = value.groups()
lines[n + 1] = f'{indent}anchored({expr} + ["{test}"]),{trail}'
sys.stdout.write("".join(lines))
