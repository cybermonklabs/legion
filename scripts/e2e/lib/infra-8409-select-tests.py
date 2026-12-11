#!/usr/bin/env python3
"""Partition all listed top-level tests without dropping examples or fuzz seeds."""
import pathlib
import re
import sys

lines = pathlib.Path(sys.argv[1]).read_text().splitlines()
index, total = int(sys.argv[2]), int(sys.argv[3])
candidates = [line for line in lines if line.startswith(("Test", "Example", "Fuzz"))]
if any(not re.fullmatch(r"(?:Test|Example|Fuzz)\w*", line) for line in candidates):
    raise SystemExit("UNKNOWN: a listed test name could not be parsed")
names = sorted(set(candidates))
control = "TestINFRA8409AuditControl"
if control not in names or len(names) < total + 1 or not 0 <= index < total:
    raise SystemExit("UNKNOWN: the test list is empty, lacks the control, or cannot be partitioned")
others = [name for name in names if name != control]
selected = others[index::total]
if not selected:
    raise SystemExit("UNKNOWN: the shard selected no suite tests")
selected.append(control)
pathlib.Path(sys.argv[4]).write_text("".join(name + "\n" for name in selected))
print("^(" + "|".join(re.escape(name) for name in selected) + ")$")
