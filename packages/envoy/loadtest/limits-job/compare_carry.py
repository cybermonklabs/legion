#!/usr/bin/env python3
"""compare_carry.py: the carry-proof comparison of two c-v1-same base captures taken from two
copies (a carried one and a fresh one) by servers built at the same base.

Usage:
  compare_carry.py --a DIR --a-targets targets.json --a-build-start T --a-writes-start T
                   --b DIR --b-targets targets.json --b-build-start T --b-writes-start T
                   [--a-gate copy-gate.json --b-gate copy-gate.json] [--show N] [--part K/N]
  compare_carry.py plan-shapes STATEMENTS.jsonl OUT.jsonl PSQL-ARGS...   (clause 5, below)
  compare_carry.py compare-plans A.jsonl B.jsonl

DIR is a capture as issue-reads-v1same compare reads it (build.json, index.jsonl, <key>.status,
<key>.body). targets.json is the copy's own (the writes phase's). The build start is the time the
copy's build began (its template phase; every time the seed or the writes made is at or after it).
The writes start is the time its writes phase began.

The rule (named masks, applied to both bodies alike before a byte comparison):
  P  pairing: reads pair by (entry, variant, target), where a target's message:<id> or block:<id>
     names its role (message:first, block:first), not its generated id.
  M1 artifact ids by placeholder: every artifact id that the copy's targets.json names is written
     artifact:<placeholder>.
  M2 other generated ids: every other UUID is written id.
  M3 build times: every RFC 3339 time at or after the copy's build start is written time:build;
     an earlier time (production's, from the shapes) is compared as it is.
  M4 unserved version hashes: a SHA-256 that equals the seed's hash of an unserved filler version,
     sha256('unserved ' || artifact id || ' ' || number) (seed-issue-shape fillerStatement), for an
     artifact and number of the copy's targets.json, is written sha256:unserved:<placeholder>/<n>;
     every other hash is compared as it is.
  M5 global event ids: an event's "id" and an "opened_event_id" (numbers of the events table's
     bigserial id, in the order concurrent writers commit) are written event; an event's
     per-issue seq is compared as it is.
  O  generated-id order: an array whose elements are equal as multisets after M1-M5, but not in
     order, is equal (rows that tie on every compared field are ordered by their generated ids).
Statuses, Content-Types and expects must be equal; a 503 on either side is a difference.
A read rests on the writes phase (tier W) where its body, before the masks, holds a time at or
after the copy's writes start or names the writes' actors; else it rests on the seed's own rows
(tier S). Both tiers are compared and reported apart.
"""
import argparse
import datetime
import hashlib
import json
import os
import re
import sys
import time

from plan_statements import explain_json, statement_rows

UUID = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}")
TIME = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)")
HEX64 = re.compile(r"\b[0-9a-f]{64}\b")
EVENT_ID = re.compile(r'"(id|opened_event_id)"(\s*:\s*)(\d+)')
ROLE = re.compile(r"\b(message|block):[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}")
WRITES_ACTORS = ("loadgen-issue-reads-writes", "loadtest-v1same")
TEXT_TYPES = ("application/json", "text/markdown", "text/tab-separated-values", "text/yaml", "text/plain")


def parse_time(s):
    s = s.replace("Z", "+00:00")
    m = re.match(r"(.*T\d\d:\d\d:\d\d)(\.\d+)?([+-]\d\d:\d\d)$", s)
    frac = (m.group(2) or ".0")[:7]
    return datetime.datetime.fromisoformat(m.group(1) + frac + m.group(3))


def at_or_after(s, start, start_text):
    """Whether the RFC 3339 time s is at or after start; a UTC time compares by its text."""
    if s.endswith("Z") and s[:19] != start_text:
        return s[:19] > start_text
    return parse_time(s) >= start


def read(path, mode="r"):
    with open(path, mode) as f:
        return f.read()


class Side:
    def __init__(self, d, targets, build_start, writes_start):
        self.dir = d
        self.build_start = parse_time(build_start)
        self.writes_start = parse_time(writes_start)
        self.build_text = self.build_start.astimezone(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S")
        self.writes_text = self.writes_start.astimezone(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S")
        t = json.loads(read(targets))
        self.placeholder = {a["id"]: name for name, a in t["artifacts"].items()}
        self.unserved = {}
        for name, a in t["artifacts"].items():
            for n in range(1, int(a.get("newest") or 0) + 1):
                h = hashlib.sha256(f"unserved {a['id']} {n}".encode()).hexdigest()
                self.unserved[h] = f"sha256:unserved:{name}/{n}"
        self.commit = json.loads(read(os.path.join(d, "build.json")))["dispatch_commit"]
        self.reads = {}
        for line in read(os.path.join(d, "index.jsonl")).splitlines():
            if not line.strip():
                continue
            r = json.loads(line)
            pair = (r["entry"], r["variant"], ROLE.sub(lambda m: m.group(1) + ":first", r["target"]))
            if pair in self.reads:
                sys.exit(f"{d}: {pair} read twice")
            self.reads[pair] = r

    def answer(self, key):
        raw = read(os.path.join(self.dir, key + ".status")).split("\n")
        try:
            body = read(os.path.join(self.dir, key + ".body"), "rb")
        except FileNotFoundError:
            body = b""
        return int(raw[0].strip()), raw[1].strip() if len(raw) > 1 else "", body

    def mask_string(self, s, seen, json_text=False):
        def unserved(m):
            u = self.unserved.get(m.group(0))
            if u is None:
                return m.group(0)
            seen["M4"] += 1
            return u

        def event(m):
            seen["M5"] += 1
            return f'"{m.group(1)}"{m.group(2)}"event"'

        def uuid(m):
            p = self.placeholder.get(m.group(0))
            if p is not None:
                seen["M1"] += 1
                return "artifact:" + p
            seen["M2"] += 1
            return "id"

        def when(m):
            t = m.group(0)
            if at_or_after(t, self.build_start, self.build_text):
                seen["M3"] += 1
                if at_or_after(t, self.writes_start, self.writes_text):
                    seen["writes_time"] += 1
                return "time:build"
            return t

        s = HEX64.sub(unserved, s)
        if json_text:
            s = EVENT_ID.sub(event, s)
        return TIME.sub(when, UUID.sub(uuid, s))


def canon(v):
    return json.dumps(v, sort_keys=True, separators=(",", ":"))


def unordered(v):
    """v with every array's elements sorted by their canonical form, bottom-up (rule O)."""
    if isinstance(v, dict):
        return {k: unordered(x) for k, x in v.items()}
    if isinstance(v, list):
        return sorted((unordered(x) for x in v), key=canon)
    return v


def first_difference(path, a, b):
    """The first JSON path, in sorted key order, where a and b differ."""
    if isinstance(a, dict) and isinstance(b, dict):
        for k in sorted(set(a) | set(b)):
            if k not in a or k not in b:
                return path + "." + k
            if a[k] != b[k]:
                return first_difference(path + "." + k, a[k], b[k])
        return None
    if isinstance(a, list) and isinstance(b, list):
        if len(a) != len(b):
            return f"{path}[length {len(a)} and {len(b)}]"
        for i, (x, y) in enumerate(zip(a, b)):
            if x != y:
                return first_difference(f"{path}[{i}]", x, y)
        return None
    return None if a == b else path


def main():
    ap = argparse.ArgumentParser()
    for s in ("a", "b"):
        ap.add_argument(f"--{s}", required=True)
        ap.add_argument(f"--{s}-targets", required=True)
        ap.add_argument(f"--{s}-build-start", required=True)
        ap.add_argument(f"--{s}-writes-start", required=True)
        ap.add_argument(f"--{s}-gate")
    ap.add_argument("--show", type=int, default=40)
    ap.add_argument("--part", default="0/1", help="K/N: compare the pairs whose ordinal is K modulo N")
    args = ap.parse_args()
    a = Side(args.a, args.a_targets, args.a_build_start, args.a_writes_start)
    b = Side(args.b, args.b_targets, args.b_build_start, args.b_writes_start)
    out = []
    counts = {k: 0 for k in ("pairs", "raw_identical", "equal_masked", "equal_order", "refusals_equal",
                             "different", "tier_S", "tier_W", "different_S", "different_W")}
    masks_used = {"M1": 0, "M2": 0, "M3": 0, "M4": 0, "M5": 0, "writes_time": 0}

    if args.a_gate and args.b_gate:
        ga = {r["name"]: r["copy"] for r in json.loads(read(args.a_gate))}
        gb = {r["name"]: r["copy"] for r in json.loads(read(args.b_gate))}
        gd = [n for n in sorted(set(ga) | set(gb)) if ga.get(n) != gb.get(n)]
        print(f"GATE {len(ga)} and {len(gb)} counts, {len(gd)} differ")
        for n in gd:
            print(f"GATE-DIFFERENT {n}: a {ga.get(n)}, b {gb.get(n)}")

    for pair in sorted(set(a.reads) - set(b.reads)):
        out.append(f"DIFFERENT {pair}: read in a and not in b")
    for pair in sorted(set(b.reads) - set(a.reads)):
        out.append(f"DIFFERENT {pair}: read in b and not in a")
    part, parts = map(int, args.part.split("/"))
    started = time.monotonic()
    for n, pair in enumerate(sorted(set(a.reads) & set(b.reads))):
        if n % parts != part:
            continue
        if n % 500 == part:
            print(f"PROGRESS pair {n} at {time.monotonic() - started:.0f}s", file=sys.stderr, flush=True)
        ra, rb = a.reads[pair], b.reads[pair]
        counts["pairs"] += 1
        name = " ".join(pair)
        if ra["expect"] != rb["expect"]:
            out.append(f"DIFFERENT {name}: expects {ra['expect']} and {rb['expect']}")
            counts["different"] += 1
            continue
        sa, ta, ba = a.answer(ra["key"])
        sb, tb, bb = b.answer(rb["key"])
        if sa != sb or sa == 503:
            out.append(f"DIFFERENT {name}: status {sa} and {sb}")
            counts["different"] += 1
            continue
        if ta != tb:
            out.append(f"DIFFERENT {name}: Content-Type {ta!r} and {tb!r}")
            counts["different"] += 1
            continue
        if ba == bb:
            counts["raw_identical"] += 1
            continue
        seen_a = {"M1": 0, "M2": 0, "M3": 0, "M4": 0, "M5": 0, "writes_time": 0}
        seen_b = dict(seen_a)
        text = any(ta.startswith(t) for t in TEXT_TYPES)
        if ta.startswith("application/json"):
            va = json.loads(a.mask_string(ba.decode(), seen_a, json_text=True))
            vb = json.loads(b.mask_string(bb.decode(), seen_b, json_text=True))
        elif text:
            try:
                va, vb = a.mask_string(ba.decode(), seen_a), b.mask_string(bb.decode(), seen_b)
            except UnicodeDecodeError:
                va, vb = ba, bb
        else:
            va, vb = ba, bb
        writes = seen_a["writes_time"] or seen_b["writes_time"] or any(w.encode() in ba or w.encode() in bb for w in WRITES_ACTORS)
        tier = "W" if writes else "S"
        counts["tier_" + tier] += 1
        for k in masks_used:
            masks_used[k] += seen_a[k] + seen_b[k]
        if va == vb:
            if sa == 400:
                counts["refusals_equal"] += 1
            else:
                counts["equal_masked"] += 1
            continue
        if isinstance(va, (str, bytes)):
            i = next((i for i, (x, y) in enumerate(zip(va, vb)) if x != y), min(len(va), len(vb)))
            d = f"offset {i} ({va[max(0, i - 30):i + 30]!r} and {vb[max(0, i - 30):i + 30]!r})"
        else:
            ua, ub = unordered(va), unordered(vb)
            if ua == ub:
                counts["equal_order"] += 1
                continue
            d = first_difference("$", ua, ub) + " (arrays in rule O's order)"
        counts["different"] += 1
        counts["different_" + tier] += 1
        out.append(f"DIFFERENT {name} (tier {tier}): the masked bodies differ at {d}")

    for line in out[: args.show]:
        print(line)
    if len(out) > args.show:
        print(f"... {len(out) - args.show} more")
    print(f"COMPARE a={a.commit} b={b.commit} " + " ".join(f"{k}={v}" for k, v in counts.items()))
    print("MASKS " + " ".join(f"{k}={v}" for k, v in masks_used.items()))
    sys.exit(1 if out else 0)


# ---- clause (5): plan shapes -------------------------------------------------------------------
#
# compare_carry.py plan-shapes STATEMENTS.jsonl OUT.jsonl PSQL-ARGS...
#     EXPLAIN (GENERIC_PLAN, FORMAT JSON) of each statement text (a statements file as
#     plan_statements.py reads it: "text" or "query", id "sha256" or the text's SHA-256) on the
#     database the psql arguments name, inside BEGIN READ ONLY ... ROLLBACK; one line a
#     statement to OUT: {statement, shape, error}.
# compare_carry.py compare-plans A.jsonl B.jsonl
#     each statement's shape on both sides; names the first statement and node that differ.
#
# A shape is the plan tree in pre-order, one line a node: its path (the child positions from the
# root, so a join's outer child is .0 and its inner .1), its node type, and the attributes that
# fix what it does: strategy, join type, partial mode, parallel awareness, scan direction, its
# place under its parent (parent relationship, subplan name), the CTE, relation (schema-qualified),
# index, function, operation and command it names. Costs, row and width estimates, workers,
# expressions and every other number of the run are left out.

SHAPE_KEYS = ("Strategy", "Join Type", "Partial Mode", "Parallel Aware", "Scan Direction",
              "Parent Relationship", "Subplan Name", "CTE Name", "Index Name", "Function Name",
              "Operation", "Command", "Conflict Resolution")


def plan_shape(node, path="0", lines=None):
    lines = [] if lines is None else lines
    attrs = [node["Node Type"]]
    if "Relation Name" in node:
        attrs.append(f"relation={node.get('Schema', 'public')}.{node['Relation Name']}")
    attrs += [f"{k.lower().replace(' ', '_')}={node[k]}" for k in SHAPE_KEYS if k in node]
    if node.get("Conflict Arbiter Indexes"):
        attrs.append("arbiters=" + ",".join(node["Conflict Arbiter Indexes"]))
    lines.append(path + " " + " ".join(str(x) for x in attrs))
    for i, child in enumerate(node.get("Plans", [])):
        plan_shape(child, f"{path}.{i}", lines)
    return lines


def plan_shapes(statements, out, psql):
    planned = failed = 0
    with open(out, "w") as f:
        for name, text in statement_rows(statements):
            node, err = explain_json(psql, text)
            rec = {"statement": name, "shape": plan_shape(node) if node is not None else None, "error": err}
            planned += node is not None
            failed += node is None
            f.write(json.dumps(rec) + "\n")
    print(f"PLAN-SHAPES planned={planned} failed={failed} out={out}")
    return failed == 0


def compare_plans(a_path, b_path):
    def load(p):
        return {r["statement"]: r for r in map(json.loads, read(p).splitlines())}
    a, b = load(a_path), load(b_path)
    differences = same = 0
    for name in sorted(set(a) | set(b)):
        ra, rb = a.get(name), b.get(name)
        if ra is None or rb is None:
            print(f"PLAN-DIFFERENT {name}: planned on one side only")
            differences += 1
            continue
        if ra["error"] or rb["error"]:
            print(f"PLAN-DIFFERENT {name}: a plan failed (a: {ra['error']}; b: {rb['error']})")
            differences += 1
            continue
        sa, sb = ra["shape"], rb["shape"]
        if sa == sb:
            same += 1
            continue
        differences += 1
        i = next((i for i, (x, y) in enumerate(zip(sa, sb)) if x != y), min(len(sa), len(sb)))
        print(f"PLAN-DIFFERENT {name} at node {i}: a {sa[i] if i < len(sa) else '(none)'!r}; b {sb[i] if i < len(sb) else '(none)'!r}")
    print(f"PLAN-COMPARE statements={len(set(a) | set(b))} same={same} different={differences}")
    return differences == 0


if __name__ == "__main__":
    if len(sys.argv) > 1 and sys.argv[1] == "plan-shapes":
        sys.exit(0 if plan_shapes(sys.argv[2], sys.argv[3], ["psql"] + sys.argv[4:]) else 1)
    elif len(sys.argv) > 1 and sys.argv[1] == "compare-plans":
        sys.exit(0 if compare_plans(sys.argv[2], sys.argv[3]) else 1)
    else:
        main()
