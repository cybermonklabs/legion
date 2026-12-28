"""bep_targets.py EVENTS.json[.gz]: one line for each target that a Bazel command named, with how it ended.

Columns: label, "target" or "test", the result. A target that the command named and that has no end reads "no end", so a
command that was cut off shows what it did not reach. Exits 2 where the file holds no expanded target pattern: a list of
nothing is no list.
"""
import collections
import gzip
import json
import sys

path = sys.argv[1]
named, ended, tests, patterns = set(), collections.defaultdict(set), {}, 0
with (gzip.open if path.endswith(".gz") else open)(path, "rt", errors="replace") as lines:
    for line in lines:
        # Only these events are read; the others are most of the file.
        if '"pattern"' not in line and '"targetCompleted"' not in line and '"testSummary"' not in line:
            continue
        try:
            event = json.loads(line)
        except ValueError:
            print("a line that is no event: the file ends in the middle of one", file=sys.stderr)
            continue
        name = event.get("id", {})
        if "pattern" in name and "expanded" in event:
            patterns += 1
            named.update(child["targetConfigured"]["label"] for child in event.get("children", []) if "targetConfigured" in child)
        elif "targetCompleted" in name and "aspect" not in name["targetCompleted"]:
            if "aborted" in event:
                result = event["aborted"].get("reason", "aborted without a reason")
            else:
                result = "built" if event.get("completed", {}).get("success") else "failed"
            ended[name["targetCompleted"]["label"]].add(result)
        elif "testSummary" in name and "testSummary" in event:
            tests[name["testSummary"]["label"]] = event["testSummary"].get("overallStatus", "no status")
if not patterns or not named:
    print(f"UNKNOWN: {path} holds {patterns} expanded patterns and {len(named)} targets", file=sys.stderr)
    sys.exit(2)
for label in sorted(named | set(ended)):
    print(label, "target", "+".join(sorted(ended[label])) if label in ended else "no end", sep="\t")
for label in sorted(tests):
    print(label, "test", tests[label], sep="\t")
