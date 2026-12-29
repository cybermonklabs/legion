import json
import pathlib
import sys

log, want, expected_tops, expected_leaves, status, failure = sys.argv[1:]
records = []
noise = []
for line in pathlib.Path(log).read_text().splitlines():
    try:
        records.append(json.loads(line))
    except json.JSONDecodeError:
        noise.append(line)

ran = {row["Test"] for row in records if row.get("Action") == "run" and row.get("Test")}
finished = {
    row["Test"]
    for row in records
    if row.get("Action") in {"pass", "fail", "skip"} and row.get("Test")
}
failed = {row["Test"] for row in records if row.get("Action") == "fail" and row.get("Test")}
skipped = {row["Test"] for row in records if row.get("Action") == "skip" and row.get("Test")}
tops = {test for test in ran if "/" not in test}
leaves = {test for test in ran if not any(other.startswith(test + "/") for other in ran)}
build_failed = any("build failed" in line or "setup failed" in line for line in noise)
for row in records:
    if row.get("Action") == "output":
        output = row.get("Output", "")
        build_failed = build_failed or "[build failed]" in output or "[setup failed]" in output
        print(output, end="")
for line in noise:
    print(line)

ok = len(tops) == int(expected_tops) and not skipped and ran == finished and not build_failed
if int(expected_leaves) >= 0:
    ok = ok and len(leaves) == int(expected_leaves)
else:
    ok = ok and len(leaves) >= int(expected_tops)
if want == "pass":
    ok = ok and int(status) == 0 and not failed
else:
    ok = ok and int(status) != 0 and failure in failed
print(
    f"CHECK {pathlib.Path(log).stem}: expected {want}; exit={status}; "
    f"top-level={len(tops)}; leaves={len(leaves)}; skipped={sorted(skipped)}; "
    f"failed={sorted(failed)}; complete={ran == finished}; build_failed={build_failed}; accepted={ok}"
)
sys.exit(0 if ok else 1)
