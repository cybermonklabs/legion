"""ran.py <extracted dir>...: per Go test target, the top-level tests that passed, failed or were skipped, against the package's declared tests."""
import collections
import os
import re
import sys

declared = {}
seen = collections.defaultdict(lambda: collections.defaultdict(set))
for root in sys.argv[1:]:
    for folder, _, files in os.walk(root):
        if "test.log" not in files:
            continue
        target = re.sub(r"_shard_\d+$", "", folder.split("testlogs/")[-1])
        with open(os.path.join(folder, "test.log"), errors="replace") as log:
            for verdict, name in re.findall(r"--- (PASS|FAIL|SKIP): (\S+)", log.read()):
                if "/" not in name:
                    seen[target][verdict].add(name)
        listing = os.path.join(folder, "test.outputs", "declared-tests.txt")
        if os.path.exists(listing):
            with open(listing) as lines:
                declared[target] = {line.strip() for line in lines if line.strip()}
for target in sorted(seen):
    got = seen[target]
    ran = set().union(*got.values())
    missing = sorted(declared.get(target, set()) - ran)
    print(target, {k: len(v) for k, v in got.items()}, "declared", len(declared.get(target, ())), "no verdict", len(missing))
    for name in sorted(got["FAIL"]):
        print("   FAIL", name)
    if missing:
        print("   no verdict:", ", ".join(missing[:12]))
