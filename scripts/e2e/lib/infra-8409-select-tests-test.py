#!/usr/bin/env python3
"""Controls for the scratch audit's test partition."""
import pathlib
import subprocess
import sys

root = pathlib.Path(sys.argv[1])
root.mkdir(parents=True, exist_ok=True)
selector = pathlib.Path(__file__).with_name("infra-8409-select-tests.py")
listing = root / "tests.txt"
control = "TestINFRA8409AuditControl"
original = ["TestAlpha", "TestBeta", "Example", "FuzzGamma", "TestDelta"]
listing.write_text("\n".join(original + [control, "ok  example/package 0.1s"]) + "\n")
seen = []
for i in range(4):
    selected = root / f"shard-{i}.txt"
    result = subprocess.run([sys.executable, str(selector), str(listing), str(i), "4", str(selected)], capture_output=True, text=True)
    if result.returncode != 0:
        raise SystemExit(result.stderr)
    names = selected.read_text().splitlines()
    if names.count(control) != 1:
        raise SystemExit(f"shard {i} lacks exactly one control: {names}")
    seen.extend(name for name in names if name != control)
if sorted(seen) != sorted(original):
    raise SystemExit(f"partition differs: {seen}")
checker = pathlib.Path(__file__).with_name("infra-8409-check-partition.py")
shards = [str(root / f"shard-{i}.txt") for i in range(4)]
missing = subprocess.run([sys.executable, str(checker), str(listing), *shards[:3]], capture_output=True, text=True)
if missing.returncode == 0 or "missing=" not in missing.stderr:
    raise SystemExit(f"missing-shard probe was not refused: {missing}")
complete = subprocess.run([sys.executable, str(checker), str(listing), *shards], capture_output=True, text=True)
if complete.returncode != 0:
    raise SystemExit(complete.stderr)
listing.write_text("\n".join(original) + "\n")
result = subprocess.run([sys.executable, str(selector), str(listing), "0", "4", str(root / "invalid.txt")], capture_output=True, text=True)
if result.returncode == 0 or "lacks the control" not in result.stderr:
    raise SystemExit(f"missing-control probe was not refused: {result}")
print("partition control: all five suite names exactly once, control in each shard; missing control refused")
