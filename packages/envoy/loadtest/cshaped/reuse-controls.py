#!/usr/bin/env python3
import json
import os
import pathlib
import subprocess
import tempfile

root = pathlib.Path(__file__).resolve().parents[4]
source = root / "packages/envoy/loadtest/cshaped_attribution.go"
text = source.read_text()
controls = {
    "merge-database-pid": ("key := cshapedReuseKey{log, db, pid, name}", 'key := cshapedReuseKey{log, "", 0, name}'),
    "drop-left-censoring": ('coverage = "left_censored"', 'coverage = "observed_parse"'),
}
with tempfile.TemporaryDirectory(prefix="reuse-controls.") as temp:
    temp = pathlib.Path(temp)
    for name, (old, new) in controls.items():
        if text.count(old) != 1:
            raise SystemExit(f"{name}: mutation anchor is not unique")
        mutant = temp / (name + ".go")
        mutant.write_text(text.replace(old, new))
        overlay = temp / (name + ".json")
        overlay.write_text(json.dumps({"Replace": {str(source): str(mutant)}}))
        command = ["flock", "-o", os.environ["REUSE_BUILD_LOCK"], "go", "test", "-p", "1", "-parallel", "1", "-count=1", "-overlay", str(overlay), "-run", "^TestCshapedAttributionReuseHistories$", "./loadtest"]
        result = subprocess.run(command, cwd=root / "packages/envoy", text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env={**os.environ, "GOMAXPROCS": "2"})
        print(name + ": " + " ".join(command), flush=True)
        print(result.stdout, end="", flush=True)
        if result.returncode == 0 or "histories:" not in result.stdout or "--- FAIL: TestCshapedAttributionReuseHistories" not in result.stdout:
            raise SystemExit(f"{name}: control did not fail its history assertion")
        print(f"CAUGHT {name} exit={result.returncode}", flush=True)
