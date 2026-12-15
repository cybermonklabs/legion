#!/usr/bin/env python3
"""Require the unchanged live driver to fail at the intended behavior assertion."""
import re
import sys

with open(sys.argv[1], encoding="utf-8") as source:
    output = source.read()
expected = sys.argv[2]
if "ok real-services:" not in output or "ok configuration-1" not in output:
    raise SystemExit("FAIL negative-control: an unrelated real behavior did not pass")
failures = re.findall(r"\bFAIL ([a-z][a-z0-9_-]*):", output)
if not failures or failures[0] != expected:
    raise SystemExit(f"FAIL negative-control: first behavior failure was {failures[:1]}, wanted {expected}")
if not re.search(r"^--- FAIL: TestControllerOnlyExchangeLive \(", output, re.MULTILINE):
    raise SystemExit("FAIL negative-control: no failure line from the actual live test")
print(f"ok negative-control: the live proof failed at {expected}")
