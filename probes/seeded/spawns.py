#!/usr/bin/env python3
"""spawns.py LOG: each action a Bazel JSON execution log holds that ran here, with its wall time."""
import json
import sys

text = open(sys.argv[1]).read()
decoder, at, rows = json.JSONDecoder(), 0, []
while True:
    while at < len(text) and text[at].isspace():
        at += 1
    if at >= len(text):
        break
    row, at = decoder.raw_decode(text, at)
    rows.append(row)
total = hits = 0
ran = []
for row in rows:
    wall = float((row.get("metrics") or {}).get("executionWallTime", "0s").rstrip("s") or 0)
    if row.get("cacheHit"):
        hits += 1
        continue
    total += wall
    ran.append((wall, row.get("mnemonic"), row.get("targetLabel"), (row.get("listedOutputs") or ["?"])[0].split("/bin/")[-1]))
for wall, mnemonic, label, output in sorted(ran, reverse=True)[:25]:
    print("  %7.1f s %s %s %s" % (wall, mnemonic, label, output[-80:]))
print("  %d actions ran here, %.1f s; %d cache hits" % (len(ran), total, hits))
