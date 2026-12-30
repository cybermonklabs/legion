#!/usr/bin/env python3
"""Run from the checkout root, on a Job with its own PostgreSQL. Every step runs; the exit code says whether one failed."""
import json, os, subprocess, time
from pathlib import Path

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
here = Path(__file__).resolve().parent
package = root / "packages/envoy"
out = Path("/work/out/servers-order")
out.mkdir(parents=True, exist_ok=True)
plan = json.loads((here / "plan.json").read_text())
if os.environ.get("LEGION_TEST_PG_DSN"):
    os.environ["DISPATCH_TEST_DATABASE_URL"] = os.environ["LEGION_TEST_PG_DSN"]
assert os.environ.get("DISPATCH_TEST_DATABASE_URL"), "a PostgreSQL server is required"
WHERE = {"docs": "./internal/dispatch/docs", "api": "./internal/dispatch/api"}
failures = []


def report(name, ok, detail=""):
    print("STEP", name, "ok" if ok else "FAILED", detail, flush=True)
    if not ok:
        failures.append(name)


def command(name, args, cwd=package):
    began = time.time()
    result = subprocess.run(args, cwd=cwd, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (out / (name + ".log")).write_text(result.stdout)
    return result, f"exit {result.returncode}, {time.time() - began:.0f} s"


def tested(name, where, tests, race=False, timeout="900s"):
    args = ["go", "test", *(["-race"] if race else []), "-json", "-tags", "testhooks", "-count=1", "-timeout=" + timeout,
            "-run", "^(" + "|".join(tests) + ")$", WHERE[where]]
    result, took = command(name, args)
    done, text, loose, broken = {}, {}, [], False
    for line in result.stdout.splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            loose.append(line)
            continue
        test, action, output = event.get("Test"), event.get("Action"), event.get("Output", "")
        broken = broken or action == "build-fail" or "[build failed]" in output or "[setup failed]" in output
        if action in {"output", "build-output"}:
            text.setdefault(test or "", []).append(output)
        if test and action in {"run", "pass", "fail", "skip"}:
            done[test] = action
    return result.returncode, took, done, broken, text, loose


def show(text, tests):
    for test in tests:
        print("----", test or "(package)")
        print("".join(text.get(test, []))[-4000:])


def must_pass(name, where, tests, **options):
    code, took, done, broken, text, loose = tested(name, where, tests, **options)
    missing = [test for test in tests if done.get(test) != "pass"]
    bad = [test for test, action in done.items() if action != "pass"]
    ok = code == 0 and not broken and not missing and not bad
    report(name, ok, f"{took}; {len(done)} tests and subtests, missing={missing}, not passed={bad}")
    if not ok:
        print("\n".join(loose[-40:]))
        show(text, ["", *bad][:12])


def must_fail(name, where, tests, wanted):
    code, took, done, broken, text, loose = tested(name, where, tests, timeout="120s")
    failed = sorted(test for test, action in done.items() if action in {"fail", "run"})
    passed = sorted(test for test, action in done.items() if action == "pass")
    absent = [test for test in wanted if test not in failed]
    ok = code != 0 and not broken and not absent
    report(name, ok, f"{took}; failed={failed}; passed={passed}; wanted and not failed={absent}")
    if not ok:
        print("\n".join(loose[-40:]))
    show(text, wanted if ok else ["", *failed][:12])


changed = plan["changed"]
result, took = command("gofmt", ["gofmt", "-l", *[str(root / path) for path in changed]])
report("gofmt", result.returncode == 0 and not result.stdout.strip() and bool(changed), f"{took}, {len(changed)} files {result.stdout}")
result, took = command("vet", ["go", "vet", "-tags", "testhooks", WHERE["docs"], WHERE["api"]])
report("vet", result.returncode == 0, took + "\n" + result.stdout[-6000:])
if failures:
    raise SystemExit("format or vet failed; nothing else ran")

must_pass("api", "api", plan["api"])
must_pass("docs", "docs", plan["docs"], timeout="1500s")
for control in plan["controls"]:
    name, patch = control["patch"].removesuffix(".patch"), here / "controls" / control["patch"]
    applied = subprocess.run(["git", "apply", str(patch)], cwd=root, text=True, capture_output=True)
    if applied.returncode:
        report("control " + name, False, "the patch does not apply: " + applied.stderr)
        continue
    try:
        for where, tests, wanted in control["runs"]:
            must_fail(f"control {name} {where}".replace(" ", "-"), where, tests, wanted)
    finally:
        subprocess.run(["git", "apply", "-R", str(patch)], cwd=root, check=True)
dirty = subprocess.check_output(["git", "status", "--porcelain", "--untracked-files=no"], cwd=root, text=True)
report("source restored", not dirty, dirty)
raced = ["TestConditionalDocumentEditDoesNotOverwriteWriterDuringTableAnchorCheck", "TestAnEditThatGetsNoConnectionBeforeItsLockIsServiceUnavailable",
         "TestALostWriteNamesTheParticipantsOfEveryProcess", "TestALiveWriteForksOnlyOnceTheOtherProcessHasStoredItsRoom"]
must_pass("docs-race", "docs", raced, race=True)
result, took = command("gazelle", ["bash", str(here / "gazelle.sh")], cwd=root)
report("gazelle", result.returncode == 0, took + "\n" + result.stdout[-1500:])
print("DONE failures:", failures or "none")
raise SystemExit(bool(failures))
