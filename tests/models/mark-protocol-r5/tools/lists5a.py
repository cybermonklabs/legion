#!/usr/bin/env python3
"""Prints, one per line, the hold invariants that mark_protocol.qnt's allInvariants conjoins (`invariants`) or the
witnesses of its Witnesses section (`witnesses`), so the runners never drift from the model.

Usage: lists5a.py invariants|witnesses [model.qnt]
"""
import os
import re
import sys

MODEL = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "mark_protocol.qnt")


def main():
    kind = sys.argv[1]
    src = open(sys.argv[2] if len(sys.argv) > 2 else MODEL).read()
    if kind == "invariants":
        body = re.search(r"val allInvariants = (.*?)\n\n", src, re.S).group(1)
        names = [n for n in re.split(r"\s+and\s+|\s+", body.strip()) if n]
    elif kind == "witnesses":
        section = src.split("// ===== Witnesses =====", 1)[1]
        names = re.findall(r"^  val (\w+) =", section, re.M)
    else:
        raise SystemExit("usage: lists5a.py invariants|witnesses [model.qnt]")
    print("\n".join(names))


if __name__ == "__main__":
    main()
