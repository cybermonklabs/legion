#!/usr/bin/env python3
"""waits.py PROFILE LABEL QUEUE_DIR ANON_FILE START: how long each large step waited for Bazel's resources, from its profile.

START is the epoch second at which the profile's clock began, near enough to pair it with the memory samples."""
import collections
import glob
import gzip
import json
import sys

profile, label, queue, anon, began = sys.argv[1:]
LARGE = ("GoModuleSeed", "HookedTestBinaries", "RepositoryParsers", "ServedParsers")
events = json.load(gzip.open(profile))["traceEvents"]
locks = collections.defaultdict(list)
for event in events:
    if event.get("cat") == "action resource lock" and event["name"].startswith("Acquiring resources for: "):
        locks[event["name"].removeprefix("Acquiring resources for: ")].append(event)
steps = []
for event in events:
    if event.get("cat") != "action processing":
        continue
    mnemonic = event.get("args", {}).get("mnemonic")
    if mnemonic not in LARGE + ("QueuedCompile",):
        continue
    name, ready, end = event["name"], event["ts"] / 1e6, (event["ts"] + event["dur"]) / 1e6
    lock = [each for each in locks.get(name, []) if ready <= each["ts"] / 1e6 <= end]
    waited = sum(each["dur"] for each in lock) / 1e6
    start = max(((each["ts"] + each["dur"]) / 1e6 for each in lock), default=ready)
    steps.append({"name": name, "large": mnemonic in LARGE, "mnemonic": mnemonic, "ready": ready, "waited": waited, "start": start, "end": end,
                  "target": event["args"].get("target", name)})
small = [step for step in steps if not step["large"]]
large = sorted((step for step in steps if step["large"]), key=lambda step: step["start"])
if not small or not large:
    print(f"{label}: UNKNOWN: the profile names {len(large)} large and {len(small)} small steps; categories {sorted({str(e.get('cat')) for e in events})[:40]}")
    sys.exit()
if not any(step["waited"] for step in small):
    print(f"{label}: UNKNOWN: no small step waited, so there was no queue; {len(locks)} waits in the profile")
rows = [json.loads(line) for line in open(anon) if line.endswith("}\n")]


def held(start, end):
    found = [row["anon"] for row in rows if float(began) + start <= row["at"] <= float(began) + end]
    return "%d" % (max(found) >> 20) if found else "UNKNOWN"


first, last = min(step["start"] for step in steps), max(step["end"] for step in steps)
empty = max(step["start"] for step in small)
print(f"{label}: whole {last - first:.0f} s; the queue of {len(small)} small steps was empty at {empty - first:.0f} s, its last step ended at {max(step['end'] for step in small) - first:.0f} s; most memory {held(first, last)} MB")
for step in large:
    waiting = sum(1 for other in small if other["ready"] <= step["start"] < other["start"])
    beside = [other for other in steps if other is not step and other["start"] < step["end"] and other["end"] > step["start"]]
    print("%s:   waited %5.0f s, ran %5.0f s, from %5.0f to %5.0f | %2d small still waiting at its start | beside it %2d small, large: %s | most memory %s MB | %s" % (
        label, step["waited"], step["end"] - step["start"], step["start"] - first, step["end"] - first, waiting, sum(1 for other in beside if not other["large"]),
        ",".join(other["target"].split(":")[-1] for other in beside if other["large"]) or "none", held(step["start"], step["end"]), step["target"].split("/")[-1]))
edges = sorted([(step["start"], 1) for step in large] + [(step["end"], -1) for step in large], key=lambda edge: (edge[0], edge[1]))
now = most = 0
for _, change in edges:
    now += change
    most = max(most, now)
wall, cpu = [], []
for path in glob.glob(queue + "/*"):
    lines = open(path).read().split("\n")
    begin, finish = map(float, lines[0].split())
    seconds = 0.0
    for word in (lines[1] + " " + lines[2]).split():
        minutes, rest = word.rstrip("s").split("m")
        seconds += int(minutes) * 60 + float(rest)
    wall.append(finish - begin)
    cpu.append(seconds)
print(f"{label}:   large steps at once, at most: {most}; a small step took {sum(wall) / len(wall):.1f} s and {sum(cpu) / len(cpu):.1f} CPU s in the mean of {len(wall)}" if wall else f"{label}:   UNKNOWN: no small step's own times in {queue}")
print(f"{label}:   {'BEFORE' if large[0]['start'] < empty else 'AFTER'} the queue was empty the first large step started")
