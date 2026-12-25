#!/usr/bin/env python3
"""Check an entry's test names against the Go TestLean_ functions of its packages, both ways.

Usage: names.py <entry-id> [--plant-entry NAME] [--plant-go NAME]
The plant flags add a name on one side only, the control that the check can fail.
"""
import json
import pathlib
import re
import sys

ws = pathlib.Path(__file__).resolve().parent.parent
daemon = ws / "packages/daemon"
entry_id = sys.argv[1]
args = sys.argv[2:]
plant_entry = args[args.index("--plant-entry") + 1] if "--plant-entry" in args else None
plant_go = args[args.index("--plant-go") + 1] if "--plant-go" in args else None

entry = json.loads((daemon / f"internal/core/lean/entries/{entry_id}.json").read_text())
wanted = set()
for t in entry["theorems"]:
    wanted.add(t["test"])
for f in entry["faults"]:
    for key in ("test", "valid_test"):
        if f.get(key):
            wanted.add(f[key])
wanted = {n for n in wanted if n.startswith("TestLean_")}
if plant_entry:
    wanted.add(plant_entry)

funcs = set()
files = 0
for pkg in entry["go"]["packages"]:
    root = daemon / pkg.replace("/...", "").lstrip("./")
    for path in root.rglob("*_test.go"):
        files += 1
        funcs.update(re.findall(r"^func (TestLean_\w+)\(", path.read_text(), re.M))
if plant_go:
    funcs.add(plant_go)

if not wanted or not funcs or files == 0:
    print(f"UNKNOWN: entry names {len(wanted)}, Go functions {len(funcs)}, test files {files}")
    sys.exit(2)
only_entry = sorted(wanted - funcs)
only_go = sorted(funcs - wanted)
print(f"{entry_id}: entry names {len(wanted)}, Go TestLean_ functions {len(funcs)} in {files} files")
print("in the entry, no Go function:", only_entry)
print("a Go function, not in the entry:", only_go)
sys.exit(1 if only_entry or only_go else 0)
