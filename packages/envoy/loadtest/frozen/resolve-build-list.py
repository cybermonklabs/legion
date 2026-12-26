#!/usr/bin/env python3
"""resolve-build-list.py < conflicted BUILD.bazel > resolved: a three-way merge's conflicts in a Bazel
file resolved by keeping both sides' lines, the head's then the control's, where every conflict is
one of whole, independent elements of a rule's srcs, deps, data or embed list: the innermost bracket
open where the conflict starts is the [ that is the direct value of that keyword in a call, and each
line of either side is one string literal with its comma. Exit 3, with the reason on stderr, for any
other conflict (in args, or inside an expression), or a file with no conflict in it; nothing else in
the file changes."""
import sys

from buildfile import element, scan

LISTS = ("srcs", "deps", "data", "embed")
text = sys.stdin.read()
lines = text.splitlines(keepends=True)


def refuse(why):
    sys.stderr.write(why + "\n")
    sys.exit(3)


out, stack, conflicts, i = [], [], 0, 0
while i < len(lines):
    line = lines[i]
    if not line.startswith("<<<<<<< "):
        if not scan(line, stack):
            refuse(f"line {i + 1}: a bracket closes one it did not open")
        out.append(line)
        i += 1
        continue
    start = i + 1
    ours, base, theirs, part = [], [], [], "ours"
    i += 1
    while i < len(lines) and not lines[i].startswith(">>>>>>> "):
        if lines[i].startswith("||||||| "):
            part = "base"
        elif lines[i].rstrip("\n") == "=======":
            part = "theirs"
        else:
            {"ours": ours, "base": base, "theirs": theirs}[part].append(lines[i])
        i += 1
    if i == len(lines):
        refuse(f"line {start}: a conflict with no end marker")
    if not stack or stack[-1][0] != "[":
        refuse(f"line {start}: the conflict is not inside a list")
    if stack[-1][1] is None:
        refuse(f"line {start}: the conflict's list is inside an expression, not the value of a keyword")
    if stack[-1][1] not in LISTS:
        refuse(f"line {start}: the conflict is in {stack[-1][1]}, not in a srcs, deps, data or embed list")
    if len(stack) < 2 or stack[-2][0] != "(" or stack[-2][1] is None:
        refuse(f"line {start}: the {stack[-1][1]} list is no keyword of a call")
    for side in (ours, theirs):
        for line in side:
            if not element(line):
                refuse(f"line {start}: {line.strip()!r} is not one whole element of the list")
    out.extend(ours + theirs)
    conflicts += 1
    i += 1
if not conflicts:
    refuse("the file holds no conflict")
sys.stdout.write("".join(out))
