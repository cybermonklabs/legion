#!/usr/bin/env python3
"""Run from the checkout root, on a Job with its own PostgreSQL. Every step runs; the exit code says whether one failed."""
import json, os, subprocess, time
from pathlib import Path

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
here = Path(__file__).resolve().parent
package = root / "packages/envoy"
out = Path("/work/out/split")
out.mkdir(parents=True, exist_ok=True)
if os.environ.get("LEGION_TEST_PG_DSN"):
    os.environ["DISPATCH_TEST_DATABASE_URL"] = os.environ["LEGION_TEST_PG_DSN"]
assert os.environ.get("DISPATCH_TEST_DATABASE_URL"), "a PostgreSQL server is required"
DOCUMENTS = "./internal/dispatch/api/tests/documents"
DOCS, PMDOC = "./internal/dispatch/docs", "./internal/dispatch/pmdoc"
CHANGED = """
internal/dispatch/api/apitest/testserver/server.go
internal/dispatch/api/apitest/testserver_docs.go
internal/dispatch/api/tests/documents/edit_time_measure_hooks_test.go
internal/dispatch/api/tests/documents/edit_time_rig_hooks_test.go
internal/dispatch/docs/growth.go
internal/dispatch/docs/stored_head.go
internal/dispatch/docs/stored_work_hooks_test.go
internal/dispatch/docs/testhooks.go
internal/dispatch/docs/websocket.go
internal/dispatch/pmdoc/block_work.go
internal/dispatch/pmdoc/block_work_hooks_test.go
internal/dispatch/pmdoc/layout.go
internal/dispatch/pmdoc/parse.go
internal/dispatch/pmdoc/readback.go
""".split()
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


def tested(name, where, tests, timeout="600s"):
    result, took = command(name, ["go", "test", "-json", "-tags", "testhooks", "-count=1", "-timeout=" + timeout,
                                  "-run", "^(" + "|".join(tests) + ")$", where])
    done, text = {}, []
    for line in result.stdout.splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            text.append(line + "\n")
            continue
        text.append(event.get("Output", ""))
        if event.get("Test") and event["Action"] in {"run", "pass", "fail", "skip"}:
            done[event["Test"]] = event["Action"]
    return result.returncode, took, done, "".join(text)


def must_pass(name, where, tests):
    code, took, done, text = tested(name, where, tests)
    missing = [test for test in tests if done.get(test) != "pass"]
    bad = [test for test, action in done.items() if action != "pass"]
    ok = code == 0 and not missing and not bad
    report(name, ok, f"{took}; {len(tests)} tests with {len(done) - len(tests)} subtests, missing={missing}, not passed={bad}; passed={sorted(done)}")
    if not ok:
        print(text[-8000:])


assert all((package / path).is_file() for path in CHANGED)
result, took = command("gofmt", ["gofmt", "-l", *CHANGED])
report("gofmt", result.returncode == 0 and not result.stdout.strip(), f"{took}, {len(CHANGED)} files {result.stdout}")
left = sorted(path.name for path in (package / "internal/dispatch/api").glob("*_test.go"))
report("no test in the old package", not left, str(left))
result, took = command("vet", ["go", "vet", "-tags", "testhooks", DOCUMENTS, "./internal/dispatch/api", "./internal/dispatch/api/apitest",
                               "./internal/dispatch/api/apitest/testserver", DOCS, PMDOC])
report("vet", result.returncode == 0, took + "\n" + result.stdout[-6000:])
result, took = command("vet-production", ["go", "vet", "./internal/dispatch/api", DOCS, PMDOC])
report("vet-production", result.returncode == 0, took + "\n" + result.stdout[-6000:])
if failures:
    raise SystemExit("format or vet failed; nothing else ran")

must_pass("documents", DOCUMENTS, ["TestTheRigFindsTheSpanOfAnEdit"])
must_pass("docs", DOCS, ["TestCountStoredWorkReportsEachDecode"])
must_pass("pmdoc", PMDOC, ["TestCountBlockWorkReportsARenderAndItsParse", "TestCountReadBacksReportsEachParse"])
code, took, done, text = tested("measurement-without-its-environment", DOCUMENTS, ["TestEditTimeHold"])
why = "EDIT_TIME_SHAPES is not set; packages/envoy/scripts/edit-time.sh sets it"
report("measurement without its environment skips", code == 0 and done == {"TestEditTimeHold": "skip"} and why in text, f"{took}; {done}")

result, took = command("edit-time", ["bash", "scripts/edit-time.sh", "any", "blocks", "1", "change,fresh"])
lines = [line for line in result.stdout.splitlines() if line.startswith(("processor", "fsync", "synchronous_commit", "SHAPE ", "EDIT ", "MEDIAN ", "ok ", "--- ", "FAIL"))]
edits, medians = (sum(line.startswith(word) for line in lines) for word in ("EDIT ", "MEDIAN "))
report("edit-time.sh any blocks 1 change,fresh", result.returncode == 0 and (edits, medians) == (16, 16), f"{took}; {edits} edits, {medians} medians")
print("\n".join(lines) if result.returncode == 0 else result.stdout[-8000:])
result, took = command("edit-time-wrong", ["bash", "scripts/edit-time.sh", "any", "history", "1"])
report("edit-time.sh any history is refused", result.returncode == 2 and "TestFiftyRewritesThroughTheRoute" in result.stdout, f"{took}; {result.stdout.splitlines()[:1]}")

result, took = command("bazel", ["bash", str(here / "bazel.sh")], cwd=root)
report("gazelle and the parts", result.returncode == 0, took + "\n" + result.stdout[-3500:])
print("DONE failures:", failures or "none")
raise SystemExit(bool(failures))
