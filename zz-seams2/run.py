#!/usr/bin/env python3
"""Run from the checkout root, on a Job with its own PostgreSQL. Every step runs; the exit code says whether one failed."""
import json, os, subprocess, time
from pathlib import Path

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
package = root / "packages/envoy"
out = Path("/work/out/seams2")
out.mkdir(parents=True, exist_ok=True)
if os.environ.get("LEGION_TEST_PG_DSN"):
    os.environ["DISPATCH_TEST_DATABASE_URL"] = os.environ["LEGION_TEST_PG_DSN"]
assert os.environ.get("DISPATCH_TEST_DATABASE_URL"), "a PostgreSQL server is required"
CHANGED = json.loads((Path(__file__).resolve().parent / "changed.json").read_text())
failures = []


def report(name, ok, detail=""):
    print("STEP", name, "ok" if ok else "FAILED", detail, flush=True)
    if not ok:
        failures.append(name)


def command(name, args, cwd=package):
    began = time.time()
    result = subprocess.run(args, cwd=cwd, text=True, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (out / (name + ".log")).write_text(result.stdout)
    return result, f"exit {result.returncode}, {time.time() - began:.0f} s"



def named(name, where, tests, extra=()):
    result, took = command(name, ["go", "test", "-json", "-tags", "testhooks", "-count=1", "-timeout=600s", *extra, "-run", "^(" + "|".join(tests) + ")$", where])
    done = {}
    for line in result.stdout.splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        if event.get("Test") and event["Action"] in {"pass", "fail", "skip"}:
            done[event["Test"]] = event["Action"]
    missing = [test for test in tests if test not in done]
    bad = {test: action for test, action in done.items() if action != "pass"}
    report(name, result.returncode == 0 and not missing and not bad, f"{took}; {len(done)} tests and subtests, missing={missing}, not passed={bad}")
    if result.returncode:
        print(result.stdout[-6000:])


result, took = command("gofmt", ["gofmt", "-l", *[path for path in CHANGED if (package / path).is_file()]])
report("gofmt", result.returncode == 0 and not result.stdout.strip(), f"{took}, {len(CHANGED)} files {result.stdout}")
WHERE = ["./cmd/dispatch", "./internal/dispatch/api/...", "./internal/dispatch/docs/...", "./internal/dispatch/pmdoc/..."]
for name, tags in (("vet of the production build", []), ("vet with the test tag", ["-tags", "testhooks"])):
    result, took = command(name.replace(" ", "-"), ["go", "vet", *tags, *WHERE])
    report(name, result.returncode == 0, took + "\n" + result.stdout[-6000:])
COUNTERS = ("docs.storedWork", "docs.CountStoredWorkForTest", "pmdoc.blockWork", "pmdoc.readBacks", "pmdoc.CountBlockWorkForTest", "pmdoc.CountReadBacksForTest")
for name, tags, held in (("the production build holds no counter", [], False), ("the test build holds the counters", ["-tags", "testhooks"], True)):
    binary = str(out / ("dispatch-" + ("test" if held else "production")))
    built, took = command(name.replace(" ", "-"), ["go", "build", *tags, "-o", binary, "./cmd/dispatch"])
    symbols = subprocess.run(["go", "tool", "nm", binary], capture_output=True, text=True).stdout
    found = [counter for counter in COUNTERS if ("dispatch/" + counter) in symbols]
    report(name, built.returncode == 0 and len(symbols) > 100000 and bool(found) == held, f"{took}, {len(symbols)} bytes of symbols, found={found}\n" + built.stdout[-3000:])
    Path(binary).unlink(missing_ok=True)
named("docs counters", "./internal/dispatch/docs", ["TestCountStoredWorkReportsEachDecode"])
named("pmdoc counters", "./internal/dispatch/pmdoc", ["TestCountBlockWorkReportsARenderAndItsParse", "TestCountReadBacksReportsEachParse"])
named("rig", "./internal/dispatch/api/tests/documents", ["TestTheRigFindsTheSpanOfAnEdit"])
result, took = command("trial", ["bash", "scripts/edit-time.sh", "any", "blocks", "1", "change,fresh"])
lines = [line for line in result.stdout.splitlines() if line.startswith(("processor", "MEDIAN", "NOT-JUDGED", "EDIT "))]
report("one trial of edit-time.sh", result.returncode == 0 and any(line.startswith("EDIT ") for line in lines), took + "\n" + "\n".join(lines[:30]))
if result.returncode:
    print(result.stdout[-4000:])
result, took = command("gazelle", ["bash", str(Path(__file__).resolve().parent / "gazelle.sh")], cwd=root)
report("gazelle", result.returncode == 0, took + "\n" + result.stdout[-1500:])
print("DONE failures:", failures or "none")
raise SystemExit(bool(failures))
