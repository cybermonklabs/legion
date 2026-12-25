#!/usr/bin/env python3
"""Checks that a focused start's zero-step ITF state equals the scripted run's state it was taken from. Prints "same
state" or the variables that differ.

Usage: samestate5a.py <itf dir> <init action name>
"""
import json
import os
import sys


def main():
    itf_dir, init = sys.argv[1], sys.argv[2]
    starts = json.load(open(os.path.join(itf_dir, "focus-starts.json")))
    s = starts[init]
    a = json.load(open(os.path.join(itf_dir, s["run"] + ".itf.json")))["states"][s["state"]]
    b = json.load(open(os.path.join(itf_dir, "start-%s.itf.json" % init)))["states"][0]
    a = {k.split("::")[-1]: v for k, v in a.items() if k != "#meta"}
    b = {k.split("::")[-1]: v for k, v in b.items() if k != "#meta"}
    diff = sorted(k for k in set(a) | set(b) if a.get(k) != b.get(k))
    print("same state" if not diff else "DIFFERS in " + " ".join(diff))


if __name__ == "__main__":
    main()
