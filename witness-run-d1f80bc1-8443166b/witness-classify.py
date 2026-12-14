#!/usr/bin/env python3
"""Sorts each failing leaf cell of one two-build witness run by what its own output shows.

Usage: python3 witness-classify.py <the run's extracted out/ directory> <classes.json to write>

A leaf cell is a test name that is no prefix of another. The witness at d1f80bc1 writes a failing
cell's stored text on its line 663 and its outcome on its line 680.
"""
import collections
import json
import re
import sys
from pathlib import Path

PREVIOUS = "bd820770ac4475b2a67483b2efa509722a8e97ec"
CURRENT = "8443166bacb002abb3f6103cb5410c693c9e14f0"
ROWS = ("TestAWriterChangeCrossesWhileBothBuildsServe", "TestAWriterChangeCrossesACutover")
LINE = re.compile(r"twobuild_writer_transition_test\.go:(\d+): (.*)")
PREFIX = re.compile(r"^input [^,]+, mode [^,]+, route [^,]+, copy [^,]*, build [^,]+ \([^)]*\)\)?, read [^:]+: ")


def unquote(text):
    try:
        return json.loads('"' + text + '"')
    except ValueError:
        return text


def writings(inputs):
    earlier, current = {}, {}
    for item in inputs["inputs"]:
        p, c = item["previous_writings"][PREVIOUS], item["current_writings"][CURRENT]
        earlier[item["name"]] = {x.strip("\n") for x in (p["live"], p["headless"])}
        current[item["name"]] = {x.strip("\n") for x in (c["live"], c["headless"])}
    return earlier, current


def input_of(name):
    parts = name.split("/")
    i = 3 if parts[2] == "cold-reads" else 2
    return parts[i + 1] if len(parts) > i + 1 else ""


def category(name, detail, outcome, earlier, current):
    stored = re.search(r'read [^:]+: version \d+, "(.*)"$', detail or "")
    readback = re.search(r'the tree read writes as "(.*)"$', outcome)
    texts = [unquote(m[1]) for m in (stored, readback) if m]
    e, c = earlier.get(input_of(name), set()), current.get(input_of(name), set())
    if "footnote_reference" in outcome and ("holds 1 children" in outcome or "want 2" in outcome):
        return "footnote-block-range"
    if e != c and any(any(x in t for x in e) and not any(x in t for x in c) for t in texts):
        return "earlier-writing-stored"
    if outcome.startswith("not observed"):
        return "not-observed"
    if outcome.startswith("refused"):
        return "refused"
    if "never stored as owing a settlement" in outcome:
        return "settlement-not-owed"
    return "other"


def main(out_dir, target):
    out = Path(out_dir)
    earlier, current = writings(json.loads((out / "inputs" / "witness-inputs.json").read_text()))
    leaves = collections.Counter()
    cells = {}
    for shard in sorted((out / "rows").iterdir()):
        for row in ROWS:
            actions, outputs = {}, collections.defaultdict(list)
            for line in open(shard / f"{row}.jsonl"):
                try:
                    event = json.loads(line)
                except ValueError:
                    continue
                test = event.get("Test")
                if not test:
                    continue
                if event.get("Action") == "output":
                    outputs[test].append(event["Output"])
                elif event.get("Action") in ("pass", "fail", "skip"):
                    actions[test] = event["Action"]
            prefixes = {"/".join(n.split("/")[:k]) for n in actions for k in range(1, n.count("/") + 1)}
            for name, action in actions.items():
                if name in prefixes:
                    continue
                leaves[(row, action)] += 1
                if action != "fail":
                    continue
                lines = {m[1]: m[2] for m in LINE.finditer("".join(outputs[name]))}
                outcome = PREFIX.sub("", lines.get("680", ""))
                cells.setdefault(category(name, lines.get("663"), outcome, earlier, current), {}).setdefault(row, []).append(name)
    counts = {cat: {row: len(names) for row, names in rows.items()} for cat, rows in cells.items()}
    Path(target).write_text(json.dumps({"leaf_cells": {f"{r}/{a}": n for (r, a), n in sorted(leaves.items())},
                                        "counts": counts, "cells": cells}, indent=1, sort_keys=True) + "\n")
    print(json.dumps({"leaf_cells": {f"{r}/{a}": n for (r, a), n in sorted(leaves.items())}, "counts": counts}, indent=1))


if __name__ == "__main__":
    main(*sys.argv[1:])
