#!/usr/bin/env python3
"""Prints an ITF trace of mark_protocol or mark_copy as one block per step: the action, then each leaf of the state that
the step changed, as path: old -> new. Clock and budget paths are left out by default; `--brief` prints the actions alone.

Usage: tracediff.py <trace.itf.json> [--from N] [--to N] [--skip prefix,prefix,...] [--only prefix,prefix,...] [--brief]
"""
import json
import sys


def val(v):
    if isinstance(v, dict):
        if "#bigint" in v:
            return int(v["#bigint"])
        if "#map" in v:
            return {str(key(k)): val(x) for k, x in v["#map"]}
        if "#set" in v:
            return sorted((val(x) for x in v["#set"]), key=repr)
        if "#tup" in v:
            return tuple(val(x) for x in v["#tup"])
        return {k: val(x) for k, x in v.items()}
    if isinstance(v, list):
        return [val(x) for x in v]
    return v


def key(k):
    k = val(k)
    return ".".join(str(x) for x in k) if isinstance(k, tuple) else k


def leaves(v, path, out):
    if isinstance(v, dict) and v:
        for k, x in v.items():
            leaves(x, path + "." + str(k) if path else str(k), out)
    else:
        out[path] = v


def main():
    args = sys.argv[1:]

    def opt(name, default):
        return args[args.index(name) + 1] if name in args else default

    lo, hi = int(opt("--from", "0")), int(opt("--to", "100000"))
    skip = [p for p in opt("--skip", "now,act,budget,gh.paths,bk,cp").split(",") if p]
    only = [p for p in opt("--only", "").split(",") if p]
    states = [{k.split("::")[-1]: v for k, v in val(s).items() if not k.startswith("#")}
              for s in json.load(open(args[0]))["states"]]
    prev = {}
    for i, s in enumerate(states):
        cur = {}
        leaves(s, "", cur)
        if lo <= i <= hi:
            a = s.get("act", {})
            why = ":" + a["why"] if a.get("why") else ""
            print("%d %s%s(%s,%s) t=%s" % (i, a.get("name"), why, a.get("sid", a.get("s")), a.get("n"), s.get("now")))
            if "--brief" in args:
                prev = cur
                continue
            for p in sorted(set(cur) | set(prev)):
                if any(p == q or p.startswith(q + ".") for q in skip):
                    continue
                if only and not any(p == q or p.startswith(q + ".") for q in only):
                    continue
                if i > 0 and cur.get(p, "<none>") != prev.get(p, "<none>"):
                    print("    %s: %s -> %s" % (p, prev.get(p, "<none>"), cur.get(p, "<none>")))
        prev = cur


if __name__ == "__main__":
    main()
