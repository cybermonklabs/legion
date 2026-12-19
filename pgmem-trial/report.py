#!/usr/bin/env python3
"""Print the trial's tables from run-trial.sh's output directory.

usage: report.py OUT RUNS

The first table is each run's exit, wall, the sandbox's CPU and the process tree's CPU (runs.tsv).
The second is each test and subtest, by its name, with its result and seconds in each run: the
action and Elapsed of its last pass, fail or skip event in that run's go test -json report.
"""
import collections, json, os, sys

out, runs = sys.argv[1], int(sys.argv[2])
sides = ["real", "pgmem"]

print("| side | run | exit | wall s | sandbox cgroup CPU s | sandbox /proc/stat CPU s | process-tree CPU s |")
print("| --- | --- | --- | --- | --- | --- | --- |")
for line in open(os.path.join(out, "runs.tsv")):
    side, run, rc, wall, sandbox, tree, proc = line.split()
    print(f"| {side} | {run} | {rc} | {wall} | {int(sandbox) / 1000:.1f} | {int(proc) / 1000:.1f} | {int(tree) / 1000:.1f} |")

results = collections.defaultdict(dict)
order = []
for side in sides:
    for run in range(1, runs + 1):
        path = os.path.join(out, f"{side}-{run}.jsonl")
        if not os.path.exists(path):
            continue
        for line in open(path, errors="replace"):
            if not line.startswith("{"):
                continue
            try:
                event = json.loads(line)
            except ValueError:
                continue
            test, action = event.get("Test"), event.get("Action")
            if not test or action not in ("pass", "fail", "skip"):
                continue
            if test not in order:
                order.append(test)
            results[test][(side, run)] = f"{action} {event.get('Elapsed', 0):.2f}"

columns = [(side, run) for run in range(1, runs + 1) for side in sides]
print()
print("| test | " + " | ".join(f"{side} {run}" for side, run in columns) + " |")
print("| --- | " + " | ".join("---" for _ in columns) + " |")
for test in order:
    print(f"| {test} | " + " | ".join(results[test].get(column, "absent") for column in columns) + " |")
