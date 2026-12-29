"""check_log.py <go test -json log> <pass|fail|observe|suite> <exit status> [test name...]

pass: exactly the named tests ran, none failed or was skipped. fail: every named test ran and failed.
observe: the named tests ran to an end; the result is printed and either result is accepted.
suite: no test failed; the names are not counted, and the skipped tests are listed.
"""
import json
import pathlib
import sys

log, want, status, *names = sys.argv[1:]
records, noise = [], []
for line in pathlib.Path(log).read_text().splitlines():
    try:
        records.append(json.loads(line))
    except json.JSONDecodeError:
        noise.append(line)


def tests(*actions):
    return {row["Test"] for row in records if row.get("Action") in actions and row.get("Test")}


ran, passed, failed, skipped = tests("run"), tests("pass"), tests("fail"), tests("skip")
output = "".join(row.get("Output", "") for row in records if row.get("Action") in {"output", "build-output"})
build_failed = any(mark in text for mark in ("build failed", "setup failed") for text in (output, *noise))
tops = {test for test in ran if "/" not in test}
complete = bool(ran) and ran == passed | failed | skipped and not build_failed
if want == "suite":
    ok = complete and int(status) == 0 and not failed
else:
    ok = complete and tops == set(names) and not skipped
    if want == "pass":
        ok = ok and int(status) == 0 and not failed
    if want == "fail":
        ok = ok and int(status) != 0 and set(names) <= failed

print(
    f"STEP {pathlib.Path(log).stem}: want {want}; exit {status}; ran {len(ran)} cases of {len(tops)} tests; "
    f"passed {len(passed)}; failed {len(failed)}; skipped {len(skipped)}; accepted {ok}"
)
for name in sorted(tops) if want != "suite" else []:
    print(f"  {'FAIL' if name in failed else 'SKIP' if name in skipped else 'PASS' if name in passed else 'NO END'} {name}")
for name in sorted(failed if want == "suite" else failed - tops):
    print(f"  failed case: {name}")
for name in sorted(skipped):
    print(f"  skipped case: {name}")
if want == "observe" or not ok:
    print(output, end="")
    print("\n".join(noise))
elif want == "fail":
    messages = [line for line in output.splitlines() if "_test.go:" in line]
    print("\n".join(line[:400] for line in messages[:12]))
sys.exit(0 if ok else 1)
