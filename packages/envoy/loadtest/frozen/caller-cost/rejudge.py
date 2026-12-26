"""Judges retained command spans of a caller-cost run again. Usage: rejudge.py <lib.sh> <dir of extracted phases>"""
import json, pathlib, re, sys
sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent)); import proof
lib, root = sys.argv[1], pathlib.Path(sys.argv[2]); records = []
for d in sorted(p.parent for p in root.rglob("access-start-offset.txt")):
    m = re.search(r"cost-(base|head)-(doc-read|held-name)-r(\d)$", d.name)
    r = proof.parse_access_span(lib, d / "dispatch.log", int((d / "access-start-offset.txt").read_text()), m[1], m[2], int(m[3]), d / "command-result.json",
                                json.loads((d / "counts-before.json").read_text()), json.loads((d / "counts-after.json").read_text()))
    records.append(r); print(d.name, "pass" if r["pass"] else "FAIL", "bytes", r["total_bytes"], "v2_ms", r["v2_times_ms"], "legacy_list", r["legacy_list"], r["reasons"])
    for q in r["requests"]: print("   ", q["method"], q["path"][:90], q["status"], q["elapsed_ms"], "ms", q["bytes"], "bytes")
if len(records) == 12:
    out = proof.cost_result(records); print("ALL", "PASS" if out["pass"] else "FAIL", out["reasons"]); print(json.dumps(out["sets"], indent=1))
