#!/usr/bin/env python3
"""resolve-build-list.py < conflicted BUILD.bazel > resolved: a three-way merge's conflicts in a Bazel
file resolved by keeping both sides' lines, the head's then the control's, where every conflict lies
inside a list: the innermost bracket open where the conflict starts is a [, and each side's lines
close every bracket they open. Exit 3, with the reason on stderr, for any other conflict, or a file
with no conflict in it; nothing else in the file changes."""
import sys

text = sys.stdin.read()
lines = text.splitlines(keepends=True)


def refuse(why):
    sys.stderr.write(why + "\n")
    sys.exit(3)


def scan(line, stack):
    """The brackets of one line of Starlark, outside strings and comments, pushed and popped."""
    quote = None
    i = 0
    while i < len(line):
        ch = line[i]
        if quote:
            if ch == "\\":
                i += 1
            elif line.startswith(quote, i):
                i += len(quote) - 1
                quote = None
        elif ch == "#":
            break
        elif ch in "\"'":
            quote = ch * 3 if line.startswith(ch * 3, i) else ch
            i += len(quote) - 1
        elif ch in "([{":
            stack.append(ch)
        elif ch in ")]}":
            if not stack or "([{"[")]}".index(ch)] != stack[-1]:
                return False
            stack.pop()
        i += 1
    return True


def balanced(side):
    stack = []
    return all(scan(line, stack) for line in side) and not stack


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
    if not stack or stack[-1] != "[":
        refuse(f"line {start}: the conflict is not inside a list")
    if not balanced(ours) or not balanced(theirs):
        refuse(f"line {start}: a side of the conflict opens or closes a bracket it does not close or open")
    out.extend(ours + theirs)
    conflicts += 1
    i += 1
if not conflicts:
    refuse("the file holds no conflict")
sys.stdout.write("".join(out))
