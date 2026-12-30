#!/usr/bin/env python3
"""Run from the checkout root, on a Job with its own PostgreSQL. Every step runs; the exit code says whether one failed."""
import json, os, subprocess, time
from pathlib import Path

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
package = root / "packages/envoy"
source = package / "internal/dispatch/docs/preloaded_edit.go"
if os.environ.get("LEGION_TEST_PG_DSN"):
    os.environ["DISPATCH_TEST_DATABASE_URL"] = os.environ["LEGION_TEST_PG_DSN"]
assert os.environ.get("DISPATCH_TEST_DATABASE_URL"), "a PostgreSQL server is required"
TEST = "TestAClientsCloseDuringARoomsLoadFailsNoRoom"
ROW = TEST + "/an_edit's_question_to_the_other_servers_before_its_lock"
failures = []


def report(name, ok, detail=""):
    print("STEP", name, "ok" if ok else "FAILED", detail, flush=True)
    if not ok:
        failures.append(name)


def command(args):
    began = time.time()
    result = subprocess.run(args, cwd=package, text=True, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    return result, f"exit {result.returncode}, {time.time() - began:.0f} s"


def rows(count):
    result, took = command(["go", "test", "-json", "-tags", "testhooks", f"-count={count}", "-timeout=900s", "-run", f"^{TEST}$", "./internal/dispatch/docs"])
    done, text = [], {}
    for line in result.stdout.splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            text.setdefault("", []).append(line + "\n")
            continue
        text.setdefault(event.get("Test", ""), []).append(event.get("Output", ""))
        if event.get("Test") and event["Action"] in {"pass", "fail", "skip"}:
            done.append((event["Test"], event["Action"]))
    return done, text, took, result.returncode


for name, tags in (("vet with the test tag", ["-tags", "testhooks"]), ("vet of the production build", [])):
    result, took = command(["go", "vet", *tags, "./internal/dispatch/docs/..."])
    report(name, result.returncode == 0, took + "\n" + result.stdout[-5000:])
if failures:
    raise SystemExit("vet failed; nothing else ran")
done, text, took, code = rows(3)
bad = sorted({test for test, action in done if action != "pass"})
report("each row, three times", code == 0 and not bad and sum(test == ROW for test, _ in done) == 3, f"{took}; {len(done)} results, not passed={bad}")
for test in ["", *bad][:6] if code else []:
    print("----", test, "\n", "".join(text.get(test, []))[-3000:])
kept = source.read_text()
line = "\terr = clientEndedLoad(ctx, err)\n"
load = "s.failedBeforeLock(ctx, \"dispatch: the load before a document edit's lock failed\", artifactID, err)"
assert kept.count(line) == 1 and kept.count(load) == 1
source.write_text(kept.replace(line, "").replace(load, load.replace("artifactID, err)", "artifactID, clientEndedLoad(ctx, err))")))
done, text, took, code = rows(1)
source.write_text(kept)
bad = sorted({test for test, action in done if action != "pass"})
said = "".join(text.get(ROW, []))
report("control: only the load follows the rule", bad == [TEST, ROW] and "a fault of the document service" in said and "logged a failure before the lock" in said, f"{took}; not passed={bad}\n{said[-2500:]}")
print("DONE failures:", failures or "none")
raise SystemExit(bool(failures))
