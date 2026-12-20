"""Count a bazel test run's results by whether they ran or came from a cache.

argv[1]: the run's build event JSON file; argv[2]: the labels tagged external (never cached);
argv[3]: the labels the run was given. A result counts as run when the BEP marks it neither
cachedLocally nor cachedRemotely (a disk cache hit is a remote hit). A given label with no result
(it failed to build, or Bazel skipped it) is listed apart. A file that holds no testResult at all
prints UNKNOWN rather than zeros.
"""

import json
import sys

bep, external_path, given_path = sys.argv[1], sys.argv[2], sys.argv[3]
external = {line.strip() for line in open(external_path) if line.strip()}
given = {line.strip() for line in open(given_path) if line.strip()}
results = {}
with open(bep) as handle:
    for line in handle:
        event = json.loads(line)
        ident = event.get("id", {})
        if "testResult" not in ident:
            continue
        label = ident["testResult"]["label"]
        result = event.get("testResult", {})
        cached = bool(result.get("cachedLocally")) or bool(result.get("executionInfo", {}).get("cachedRemotely"))
        previous = results.get(label)
        # One entry per label: a label counts as run when any of its results ran.
        results[label] = (result.get("status", "NO_STATUS"), cached and (previous is None or previous[1]))

if not results:
    print("UNKNOWN: no testResult in", bep)
    sys.exit(0)


def public(labels):
    return [label for label in labels if not label.endswith(("_inner", "_run", "_service"))]


run = sorted(label for label, (_, cached) in results.items() if not cached)
run_cacheable = [label for label in run if label not in external]
run_external = [label for label in run if label in external]
missing = sorted(given - set(results))
print(f"given {len(given)} results {len(results)} no-result {len(missing)}")
print(f"run {len(run)}: cacheable {len(run_cacheable)} (public {len(public(run_cacheable))}), external {len(run_external)}")
print(f"cached {len(results) - len(run)}")
statuses = {}
for status, _ in results.values():
    statuses[status] = statuses.get(status, 0) + 1
print("statuses", json.dumps(statuses, sort_keys=True))
print("-- run, cacheable")
for label in run_cacheable:
    print(label)
print("-- run, external")
for label in run_external:
    print(label)
print("-- no result")
for label in missing:
    print(label)
