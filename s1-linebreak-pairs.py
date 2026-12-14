#!/usr/bin/env python3
"""Pair changed-line diagnostics with their nearest baseline diagnostic."""
import difflib
import json
import sys
from pathlib import Path

data = json.loads(Path(sys.argv[1]).read_text())
old = {(p, rule, text) for p, _, rule, text in data["before"]}
changed = {p: set(lines) for p, lines in data["changed"].items()}
suspect = [d for d in data["after"] if d[1] in changed[d[0]] and (d[0], d[2], d[3]) not in old]
if not suspect:
    raise SystemExit("UNKNOWN: no unmatched changed-line diagnostics to classify")
for path, line, rule, text in suspect:
    candidates = [x for x in data["before"] if x[0] == path and x[2] == rule]
    if not candidates:
        print(f"{path}:{line}: {text}\n  baseline: NONE")
        continue
    best = max(candidates, key=lambda x: difflib.SequenceMatcher(None, x[3], text).ratio())
    score = difflib.SequenceMatcher(None, best[3], text).ratio()
    print(f"{path}:{line}: {text}\n  closest ({score:.2f}) {best[0]}:{best[1]}: {best[3]}")
