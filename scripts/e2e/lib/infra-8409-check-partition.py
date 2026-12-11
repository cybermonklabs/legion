#!/usr/bin/env python3
"""Check that the shard manifests cover every listed test exactly once."""
import collections
import pathlib
import re
import sys

control = "TestINFRA8409AuditControl"
listing = pathlib.Path(sys.argv[1]).read_text().splitlines()
candidates = [line for line in listing if line.startswith(("Test", "Example", "Fuzz"))]
if any(not re.fullmatch(r"(?:Test|Example|Fuzz)\w*", line) for line in candidates):
    raise SystemExit("UNKNOWN: a listed test name could not be parsed")
expected = set(candidates) - {control}
if not expected or control not in candidates:
    raise SystemExit("UNKNOWN: missing suite tests or control")
seen = collections.Counter()
for name in sys.argv[2:]:
    tests = pathlib.Path(name).read_text().splitlines()
    if tests.count(control) != 1:
        raise SystemExit(f"UNKNOWN: {name} lacks exactly one control")
    seen.update(test for test in tests if test != control)
missing = sorted(expected - seen.keys())
extra = sorted(seen.keys() - expected)
duplicates = sorted(name for name, count in seen.items() if count != 1)
if missing or extra or duplicates:
    raise SystemExit(f"UNKNOWN: missing={missing}, extra={extra}, duplicates={duplicates}")
print(f"covered {len(expected)} listed suite tests exactly once across {len(sys.argv)-2} shards; control in each")
