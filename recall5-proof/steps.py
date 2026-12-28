"""steps.py EVIDENCE_V4 EVIDENCE_V5: the controls' search seconds of two whole runs, by the steps that both ran and those that one ran."""
import collections, json, sys


def read(path):
    seconds, searches, exact = collections.Counter(), collections.Counter(), 0
    for line in open(path):
        record = json.loads(line)
        if record["kind"] == "control":
            v = record["value"]
            key = v["kind"], v["case"], v["form"], v["name"]
            seconds[key] += v["run"]["seconds"]
            searches[key] += 1
        exact += record["kind"] == "exact"
    return seconds, searches, exact


(old, old_n, old_exact), (new, new_n, new_exact) = map(read, sys.argv[1:])
both = old.keys() & new.keys()
print(f"exact records: version 4 {old_exact}, version 5 {new_exact}")
print(f"steps that both ran: {len(both)}; version 4 {sum(old[k] for k in both):.1f} s, version 5 {sum(new[k] for k in both):.1f} s")
for label, mine, count, other in (("4", old, old_n, new), ("5", new, new_n, old)):
    only = mine.keys() - other.keys()
    print(f"steps that only version {label} ran: {len(only)}, {sum(count[k] for k in only)} searches, {sum(mine[k] for k in only):.1f} s")
    for k in sorted(only):
        print(f"  {'|'.join(k)} {count[k]} searches {mine[k]:.1f} s")
print("the steps that both ran and that differ most:")
for k in sorted(both, key=lambda k: -abs(new[k] - old[k]))[:8]:
    print(f"  {'|'.join(k)} version 4 {old[k]:.1f} s, version 5 {new[k]:.1f} s")
