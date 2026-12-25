#!/usr/bin/env python3
"""Checks that a focused start's zero-step ITF state equals the scripted-run state it was taken from, or, given a second
argument, that the same scripted run in a patched tree (its ITF file) reaches the same state at the same step.

Usage: samestate.py <init action name> [patched run ITF]   (prints "same state" or what differs)
"""
import json
import sys

SCRATCH = __file__.rsplit("/tools/", 1)[0]


def norm(v):
    """Canonical form: sets and maps sorted, so element order does not matter."""
    if isinstance(v, dict):
        if "#set" in v:
            return ["#set"] + sorted((norm(x) for x in v["#set"]), key=json.dumps)
        if "#map" in v:
            return ["#map"] + sorted(([norm(k), norm(x)] for k, x in v["#map"]), key=json.dumps)
        if "#bigint" in v:
            return int(v["#bigint"])
        return {k: norm(x) for k, x in v.items() if k != "#meta"}
    if isinstance(v, list):
        return [norm(x) for x in v]
    return v


def main():
    init = sys.argv[1]
    starts = json.load(open(SCRATCH + "/evidence-r4b/focus-starts.json"))
    src = json.load(open("%s/evidence-r4b/itf/%s.itf.json" % (SCRATCH, starts[init]["run"])))["states"][starts[init]["state"]]
    try:
        if len(sys.argv) > 2:
            got = json.load(open(sys.argv[2]))["states"][starts[init]["state"]]
        else:
            got = json.load(open("%s/evidence-r4b/traces/start-%s.itf.json" % (SCRATCH, init)))["states"][0]
    except (OSError, IndexError, ValueError) as e:
        print("no state to compare (%s)" % type(e).__name__)
        return
    a = {k.split("::")[-1]: norm(v) for k, v in src.items() if k != "#meta"}
    b = {k.split("::")[-1]: norm(v) for k, v in got.items() if k != "#meta"}
    diff = sorted(k for k in set(a) | set(b) if a.get(k) != b.get(k))
    print("same state" if not diff else "DIFFERS in " + " ".join(diff))


if __name__ == "__main__":
    main()
