import json
from pathlib import Path
import sys


def require(condition, message):
    if not condition:
        raise SystemExit(message)


def prepare(root, payload, work):
    package = root / "packages/envoy/internal/dispatch/pmdoc"
    target = package / "zz_history_count_control_test.go"
    require(not target.exists(), f"refusing to overlay existing file: {target}")
    original = (package / "update.go").read_text()
    walk = "\t\tdelta = append(delta, pastMarksAt(ytext, index)...)\n"
    require(original.count(walk) == 1, "expected exactly one replacement marker walk")
    mutant = work / "no-marker-walk.go"
    mutant.write_text(original.replace(walk, "", 1))
    replacements = {str(target): str(payload / "control_test.go.txt")}
    (work / "head-overlay.json").write_text(json.dumps({"Replace": replacements}))
    replacements[str(package / "update.go")] = str(mutant)
    (work / "no-marker-walk-overlay.json").write_text(json.dumps({"Replace": replacements}))


def assert_inputs(paths):
    files = [json.loads(path.read_text()) for path in paths]
    base, unchanged, mutant = files
    require(len({file["commit"] for file in files}) == 3, "control commit ids must differ")
    expected_trials = [{"case": 0, "seed": seed} for seed in range(6000)]
    for path, file in zip(paths, files):
        require(file["set"] == "edges", f"{path}: expected set edges")
        require(len(file["cases"]) == 1, f"{path}: expected one focused case")
        require(file["trials"] == expected_trials, f"{path}: expected 6000 distinct page seeds")
        require(file["rewritten"] == [], f"{path}: unexpected rewritten states")
        require(file["cases"][0]["client"] == 1_000_000, f"{path}: unexpected server id")
        require(file["cases"][0]["state"] == base["cases"][0]["state"], f"{path}: start states differ")
    require(base["cases"] == unchanged["cases"], "unchanged control produced another server update")
    require(base["cases"][0]["write"] != mutant["cases"][0]["write"], "writer mutation produced the unchanged server update")
    print("INPUTS: one real state, server 1000000, 6000 distinct page seeds; unchanged update identical; mutant update differs")


if len(sys.argv) == 5 and sys.argv[1] == "prepare":
    prepare(*(Path(value).resolve() for value in sys.argv[2:]))
elif len(sys.argv) == 5 and sys.argv[1] == "assert-inputs":
    assert_inputs([Path(value) for value in sys.argv[2:]])
else:
    raise SystemExit("usage: python3 control.py prepare <root> <payload> <work> | assert-inputs <base.json> <unchanged.json> <mutant.json>")
