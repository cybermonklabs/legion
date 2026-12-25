#!/usr/bin/env python3
"""Tester's throwaway: per control in a batch, which top-level tests failed and which passed."""
import re, sys, pathlib
for b in sys.argv[1:]:
    log = pathlib.Path(f"batches/{b}/run.log").read_text(errors="replace")
    for m in re.finditer(r"=== CONTROL (\S+) BEGIN[\s\S]*?=== CONTROL \1 EXIT=(\d+)", log):
        sec = m.group(0)
        fails = sorted(set(re.findall(r"^--- FAIL: (Test\w+) ", sec, re.M)))
        passes = sorted(set(re.findall(r"^--- PASS: (Test\w+) ", sec, re.M)))
        short = lambda n: n.replace("TestEveryCommentRoute", "ECR.")
        print(f"{m.group(1)}\texit={m.group(2)}\tFAIL={','.join(map(short, fails))}\tPASS={','.join(map(short, passes))}")
