#!/usr/bin/env python3
"""Run from the checkout root, on a Job with its own PostgreSQL. Every step runs; the exit code says whether one failed."""
import json, os, re, subprocess, time
from pathlib import Path

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
here = Path(__file__).resolve().parent
package = root / "packages/envoy"
out = Path("/work/out/row-step7")
out.mkdir(parents=True, exist_ok=True)
plan = json.loads((here / "plan.json").read_text())
if os.environ.get("LEGION_TEST_PG_DSN"):
    os.environ["DISPATCH_TEST_DATABASE_URL"] = os.environ["LEGION_TEST_PG_DSN"]
assert os.environ.get("DISPATCH_TEST_DATABASE_URL"), "a PostgreSQL server is required"
PM, DOCS, API = "./internal/dispatch/pmdoc", "./internal/dispatch/docs", "./internal/dispatch/api"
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


def exactly(names):
    return "^(" + "|".join(names) + ")$"


def go_test(name, where, pattern, race=False, timeout="900s"):
    args = ["go", "test", *(["-race"] if race else []), "-json", "-tags", "testhooks", "-count=1", "-timeout=" + timeout, where]
    result, took = command(name, args + (["-run", pattern] if pattern else []))
    ran, passed, bad, text, loose = set(), set(), [], {}, []
    for line in result.stdout.splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            loose.append(line)
            continue
        test, action = event.get("Test"), event.get("Action")
        if action in {"output", "build-output"}:
            text.setdefault((test or "").split("/")[0], []).append(event.get("Output", ""))
        if test and action == "run":
            ran.add(test)
        if test and action == "pass":
            passed.add(test)
        if test and action in {"fail", "skip"}:
            bad.append((action, test))
    return result.returncode, took, ran, passed, bad, {k: "".join(v) for k, v in text.items()}, loose


def must_pass(name, where, required, pattern=None, whole=False, **options):
    code, took, ran, passed, bad, text, loose = go_test(name, where, None if whole else pattern or exactly(required), **options)
    tops = {test for test in ran if "/" not in test}
    if whole:
        bad = [entry for entry in bad if entry[0] == "fail"]
    missing = sorted(set(required) - tops)
    ok = code == 0 and not bad and not missing and bool(ran) and (whole or ran == passed)
    report(name, ok, f"{took}, {len(tops)} tests, {len(ran)} cases, missing={missing}, bad={bad[:12]}")
    if not ok:
        for test in sorted({entry[1].split("/")[0] for entry in bad}) or [""]:
            print(text.get(test, "")[-6000:], flush=True)
        print("\n".join(loose)[-4000:], flush=True)
    return ok


def control(name, where, wanted):
    """wanted: test -> text that its failure must hold"""
    patch = here / "controls" / (name + ".patch")
    label = "control-" + name + "-" + where.rsplit("/", 1)[1]
    subprocess.run(["git", "apply", "--check", str(patch)], cwd=root, check=True)
    subprocess.run(["git", "apply", str(patch)], cwd=root, check=True)
    try:
        code, took, ran, passed, bad, text, loose = go_test(label, where, exactly(wanted))
    finally:
        subprocess.run(["git", "apply", "-R", str(patch)], cwd=root, check=True)
    failed = {test for action, test in bad if action == "fail"}
    wrong = [test for test, words in wanted.items() if test not in failed or words not in text.get(test, "")]
    ok = code != 0 and not wrong
    report(label, ok, f"{took}, failed as intended={sorted(set(wanted) - set(wrong))}, not={wrong}")
    for test in wanted:
        lines = [line for line in text.get(test, "").splitlines() if "_test.go:" in line]
        print("  ", test, "|", *(line.strip()[:300] for line in lines[:3]), sep="\n      ", flush=True)
    if not ok:
        print("\n".join(loose)[-4000:], text.get("", "")[-2000:], flush=True)


formatted, _ = command("gofmt", ["gofmt", "-l", *plan["gofiles"]])
report("gofmt", formatted.returncode == 0 and not formatted.stdout.strip(), formatted.stdout.strip())
for name, args in {
    "vet-testhooks": ["go", "vet", "-tags", "testhooks", PM + "/...", DOCS, API],
    "vet-plain": ["go", "vet", PM + "/...", DOCS],
}.items():
    vet, took = command(name, args)
    report(name, vet.returncode == 0, took)
    print(vet.stdout[-6000:], flush=True)
if failures:
    print("ROW STEP 7 stops before the tests, failures:", failures, flush=True)
    raise SystemExit(1)

must_pass("pmdoc-new", PM, plan["new"])
must_pass("pmdoc-kept", PM, plan["old"])

skips, same = "TestAWriteSkipsWhatTheEditLeftAlone", "stores another update than the whole compare"
cell, block = "TestAnEditOfOneCellListsTheOtherRowsAndNotTheirCells", "TestAnEditOfOneBlockListsNothingInTheOthers"
control("i-trust-a-changed-row", PM, {skips: same, "TestAWriteThatSkipsUnchangedRowsStoresTheSameUpdate": same})
control("ii-trust-a-block-with-a-stamped-id", PM, {
    skips: "which differs from its stored element",
    "TestAWriteThatSkipsUnchangedBlocksStoresTheSameUpdate": "which differs from its stored element",
})
control("iii-drop-the-known-pairs", PM, {cell: "more children", block: "the write lists"})
control("iii-drop-the-known-pairs", DOCS, {"TestAnEditOfOneCellDoesNotCompareTheCellsOfTheOtherRows": "more children"})
control("iv-one-inexact-node-spoils-the-document", PM, {
    cell: "a cell emptied true", block: "a block emptied true", skips: "which the edit left alone",
})
clean = subprocess.run(["git", "diff", "--quiet", "HEAD"], cwd=root).returncode == 0
report("controls-restored", clean)

must_pass("docs-rows-and-preload", DOCS, plan["docs"], pattern="^(" + "|".join(plan["docs"]) + "|" + plan["older"] + ")$", race=True)
must_pass("docs-caps", DOCS, plan["caps"])
must_pass("api-counts", API, plan["api"])
must_pass("pmdoc-whole", PM, plan["new"] + plan["old"], whole=True, timeout="1800s")

gazelle, took = command("gazelle", ["bash", str(here / "gazelle.sh")], cwd=root)
report("gazelle", gazelle.returncode == 0, took)
print(gazelle.stdout[-2500:], flush=True)
print("ROW STEP 7 failures:", failures, flush=True)
raise SystemExit(bool(failures))
