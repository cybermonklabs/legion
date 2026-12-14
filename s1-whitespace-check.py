#!/usr/bin/env python3
"""Check that S1's sentence reflow changes no non-whitespace text."""
import re
import subprocess
import sys

repo, before, after = sys.argv[1:]
def git(*args):
    return subprocess.check_output(["git", "-C", repo, *args])

def fold(data):
    return re.sub(rb"\s+", b" ", data).strip()

def preserves(old, new):
    return fold(old) == fold(new) and len(new) <= len(old)

if not preserves(b"First sentence. Second sentence.", b"First sentence.\nSecond sentence."):
    raise SystemExit("UNKNOWN: the whitespace control was not accepted")
if preserves(b"First sentence. Second sentence.", b"First sentence. Different sentence."):
    raise SystemExit("UNKNOWN: the word-change control was not rejected")
if preserves(b"First sentence.", b"First sentence. "):
    raise SystemExit("UNKNOWN: the growing-whitespace control was not rejected")
paths = git("diff", "--name-only", before, after).decode().splitlines()
if len(paths) != 7:
    raise SystemExit(f"UNKNOWN: expected seven changed prompt files, found {len(paths)}: {paths}")
for path in paths:
    old, new = git("show", f"{before}:{path}"), git("show", f"{after}:{path}")
    if not preserves(old, new):
        raise SystemExit(f"FAIL: {path} changed text or grew ({len(old)} -> {len(new)})")
    print(f"PASS {path}: {len(old)} -> {len(new)} bytes, identical after folding whitespace")
print("CONTROL: a space-to-newline edit matched; changed wording and added whitespace did not")
