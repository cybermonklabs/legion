#!/usr/bin/env python3
"""Refuse a named-test comparison when its test list differs."""
import collections
import pathlib
import sys

expected = pathlib.Path(sys.argv[1]).read_text().splitlines()
listed = pathlib.Path(sys.argv[2]).read_text().splitlines()
seen = [line for line in listed if line.startswith("Test")]
if not expected or len(set(expected)) != len(expected):
    raise SystemExit("UNKNOWN: the expected test list is empty or repeats a name")
counts = collections.Counter(seen)
if set(counts) != set(expected) or any(count != 1 for count in counts.values()):
    raise SystemExit(f"UNKNOWN: expected {expected}, listed {seen}")
print(f"verified {len(expected)} named tests, each present once")
