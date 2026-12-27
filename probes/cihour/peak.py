#!/usr/bin/env python3
"""The run's memory so far, for a heartbeat: peak.py WATCH.jsonl GC.log

The peak of the last minute and of the whole run, each with the processes that held it, and Bazel's
heap after its last collections. What a full or a mixed collection leaves is the nearest to the live
heap that the log gives; what a young one leaves still holds garbage.
"""
import json
import re
import sys

rows = []
with open(sys.argv[1]) as file:
    for line in file:
        try:
            rows.append(json.loads(line))
        except json.JSONDecodeError:
            continue


def tell(title, row):
    kinds = row["kinds"]
    held = sum(kinds.get(k, 0) for k in ("anon", "shmem", "kernel")) - kinds.get("slab_reclaimable", 0)
    print(f"PEAK {title}: at {row['at']:.0f} held {held / 1e9:.2f} GB (anon {kinds.get('anon', 0) / 1e9:.2f} shmem {kinds.get('shmem', 0) / 1e9:.2f} "
          f"kernel {kinds.get('kernel', 0) / 1e9:.2f} of it reclaimable slab {kinds.get('slab_reclaimable', 0) / 1e9:.2f}; file {kinds.get('file', 0) / 1e9:.2f}), "
          f"by {row['largest']}")


if rows:
    # INFRA-9354's bound: what cannot be given back, at most 15 GB on a hosted runner of 16.76.
    size = lambda row: sum(row["kinds"].get(k, 0) for k in ("anon", "shmem", "kernel")) - row["kinds"].get("slab_reclaimable", 0)
    tell("of the run", max(rows, key=size))
    tell("of the last minute", max((r for r in rows if r["at"] > rows[-1]["at"] - 62), key=size))
pauses = []
with open(sys.argv[2], errors="replace") as file:
    for line in file:
        found = re.search(r"GC\(\d+\) (Pause .*?) (\d+)M->(\d+)M\((\d+)M\)", line)
        if found:
            pauses.append((found[1], int(found[2]), int(found[3]), int(found[4])))
print("HEAP last:", pauses[-1:] or "none")
deep = [p for p in pauses if "Full" in p[0] or "Mixed" in p[0]]
print("HEAP after the last mixed or full collections:", deep[-3:] or "none", "; count of full", sum("Full" in p[0] for p in pauses))
