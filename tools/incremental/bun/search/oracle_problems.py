#!/usr/bin/env python3
"""oracle_problems.py RUN_DIR...: every oracle problem of the walks (steps.jsonl), by form; for a problem that names a
test file, whether the walk's incremental run kept that file's unit at that step (its line in steps/NNNN/incremental.out
where the step was kept, else the verdicts in steps.jsonl)."""
import collections
import json
import os
import re
import sys

forms = collections.Counter()
kept_hits = []
examples = {}
steps_with = 0
for run in sys.argv[1:]:
    for line in open(os.path.join(run, "steps.jsonl")):
        r = json.loads(line)
        probs = r.get("oracle_problems") or []
        if probs:
            steps_with += 1
        verdicts = r.get("incremental") or {}
        for p in probs:
            m = re.match(r"^(\S+): junit says (\d+) failures, the text says (\w+)$", p)
            if m:
                unit = m.group(1)
                text = verdicts.get(unit) if isinstance(verdicts, dict) else None
                v = text.split()[0] if text else "absent"
                if v in ("kept", "restored"):
                    kept_hits.append((run, r["step"], unit, p))
                form += f", unit {v}"
            elif p.startswith("bun says"):
                form = "bun's file count differs from the sections read"
            elif p.startswith("no line"):
                form = "no line `Ran N tests across M files`"
            elif p.startswith("junit not read"):
                form = "junit not read"
            else:
                form = "other"
            forms[form] += 1
            examples.setdefault(form, f"{os.path.basename(run)} step {r['step']}: {p[:200]}")
print(f"steps with an oracle problem: {steps_with}; problems: {sum(forms.values())}")
for f, n in forms.most_common():
    print(f"{n:5d}  {f}  e.g. {examples[f]}")
print(f"problems on a unit that the incremental run kept: {len(kept_hits)}")
for h in kept_hits:
    print("  ", h)
