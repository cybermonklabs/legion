#!/usr/bin/env python3
"""Judges cb-word-index's present search phases (INFRA-7302 Verification v63).

Reads the PRESENT_RESULT lines of each phase's test log, prints each listed statement's and each
request's p50 and p95 in every phase as a table, and judges the phase named --new against the two
gin (search) phases named --gin: each listed statement's p50 and p95 there, both builds' statements
included, is at most the slower of the two gin runs plus 5 ms; and each listed statement's plan of a
kind (for its values, or its generic plan) reads search_items_search wherever the same kind of plan
of the same statement in the same search read it in either gin run. A listed statement is one whose
plan of either kind, or whose idx_scan over its analyzed run, read search_items_search in any phase.
Exit 0 where every bar holds, 1 where one fails, 2 where the logs cannot be read.
"""

import argparse
import json
import math
import sys

INDEX = "search_items_search"
SLACK_MS = 5.0


def percentile(values, share):
    ordered = sorted(values)
    if not ordered:
        return math.nan
    rank = max(1, math.ceil(share * len(ordered)))
    return ordered[rank - 1]


def read_results(paths):
    results = {}
    for path in paths:
        with open(path, encoding="utf-8", errors="replace") as log:
            for line in log:
                at = line.find("PRESENT_RESULT ")
                if at < 0:
                    continue
                record = json.loads(line[at + len("PRESENT_RESULT "):])
                key = (record["build"], record["phase"], record["search"], record["scope"], record["shape"])
                results[key] = record
    return results


def reads_index(record, kind):
    return INDEX in (record.get(kind) or [])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--gin", nargs=2, required=True, metavar="PHASE", help="the two gin (search) phases")
    parser.add_argument("--new", required=True, metavar="PHASE", help="the phase judged against them")
    parser.add_argument("--table", required=True, help="the TSV table to write")
    parser.add_argument("--verdict", required=True, help="the JSON verdict to write")
    parser.add_argument("--build", help="judge this build's statements alone (head or base)")
    parser.add_argument("logs", nargs="+")
    args = parser.parse_args()
    try:
        results = read_results(args.logs)
    except (OSError, ValueError, KeyError) as error:
        print(f"cannot read the results: {error}", file=sys.stderr)
        return 2
    phases = list(args.gin) + [args.new]
    shapes = sorted({(b, s, c, h) for (b, p, s, c, h) in results if p in phases and args.build in (None, b)})
    listed = set()
    for build, search, scope, shape in shapes:
        if shape == "request":
            continue
        for phase in phases:
            record = results.get((build, phase, search, scope, shape))
            if record and (reads_index(record, "custom_plan_indexes") or reads_index(record, "generic_plan_indexes")
                           or record.get("index_scans", 0) > 0):
                listed.add((build, search, scope, shape))
    failures = []
    rows = []
    for build, search, scope, shape in shapes:
        if shape != "request" and (build, search, scope, shape) not in listed:
            continue
        spreads = {}
        for phase in phases:
            record = results.get((build, phase, search, scope, shape))
            if record:
                times = record["times_ms"]
                spreads[phase] = (percentile(times, 0.5), percentile(times, 0.95), record)
        label = next((spread[2].get("label", "") for spread in spreads.values()), "")
        row = [build, search, scope, shape, label]
        for phase in phases:
            if phase in spreads:
                p50, p95, record = spreads[phase]
                row += [f"{p50:.2f}", f"{p95:.2f}", ",".join(record.get("custom_plan_indexes") or []) or "-",
                        ",".join(record.get("generic_plan_indexes") or []) or (record.get("generic_note") or "-"),
                        str(record.get("index_scans", 0))]
            else:
                row += ["not sent"] * 5
        rows.append(row)
        if shape == "request":
            continue
        name = f"{build} {search} in {scope}: {label} {shape}"
        if args.new not in spreads or not all(phase in spreads for phase in args.gin):
            failures.append(f"{name} was not sent in every phase, so it was not judged")
            continue
        new50, new95, new = spreads[args.new]
        slow50 = max(spreads[phase][0] for phase in args.gin)
        slow95 = max(spreads[phase][1] for phase in args.gin)
        if new50 > slow50 + SLACK_MS:
            failures.append(f"{name}: p50 {new50:.2f} ms in {args.new}, past the slower gin run's {slow50:.2f} ms plus {SLACK_MS:g} ms")
        if new95 > slow95 + SLACK_MS:
            failures.append(f"{name}: p95 {new95:.2f} ms in {args.new}, past the slower gin run's {slow95:.2f} ms plus {SLACK_MS:g} ms")
        for kind, what in (("custom_plan_indexes", "plan for its values"), ("generic_plan_indexes", "generic plan")):
            if any(reads_index(spreads[phase][2], kind) for phase in args.gin) and not reads_index(new, kind):
                failures.append(f"{name}: its {what} read {INDEX} on gin (search) and reads {','.join(new.get(kind) or []) or 'no index'} in {args.new}")
    header = ["build", "search", "scope", "shape", "function"]
    for phase in phases:
        header += [f"{phase} p50 ms", f"{phase} p95 ms", f"{phase} plan for its values", f"{phase} generic plan", f"{phase} idx_scan"]
    with open(args.table, "w", encoding="utf-8") as table:
        table.write("\t".join(header) + "\n")
        for row in rows:
            table.write("\t".join(row) + "\n")
    verdict = {"phases": phases, "listed_statements": len(listed), "rows": len(rows), "failures": failures, "holds": not failures}
    with open(args.verdict, "w", encoding="utf-8") as out:
        json.dump(verdict, out, indent=2)
    print(f"{len(listed)} listed statements, {len(rows)} rows; {len(failures)} failures")
    for failure in failures:
        print("FAIL: " + failure)
    return 0 if not failures else 1


if __name__ == "__main__":
    sys.exit(main())
