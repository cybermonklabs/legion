#!/usr/bin/env python3
"""Run from the checkout root, on a Job with its own PostgreSQL. The exit code says whether a step failed."""
import json, os, shutil, subprocess, tempfile, time
from pathlib import Path

NEWER, OLDER = "a38823c0b8912fcb108393d9943e499af9242743", "aa4eb952116edd592e90481a8c79e8a7d04e64ee"
PUBLIC = "https://github.com/cybermonklabs/legion"
TEST = "TestTheReleaseBeforeServesAMergedHistory"
PHASES = [("newer", "newer", None), ("older", "older", "newer"), ("broken", "older", "older"), ("newer-again", "newer", "older")]
MARKERS = ("CHECK ", "STORED ", "BROKEN ", "LOG ", "DATABASE ", "FINDING")

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
source = Path(__file__).resolve().parent / "older_server_test.go"
out = Path("/work/out/older")
facts = out / "facts"
shutil.rmtree(facts, ignore_errors=True)
facts.mkdir(parents=True)
Path("/work/tmp").mkdir(parents=True, exist_ok=True)
work = Path(tempfile.mkdtemp(prefix="older-", dir="/work/tmp"))
os.environ["TMPDIR"] = str(work / "tmp")
(work / "tmp").mkdir()
if os.environ.get("LEGION_TEST_PG_DSN"):
    os.environ["DISPATCH_TEST_DATABASE_URL"] = os.environ["LEGION_TEST_PG_DSN"]
assert os.environ.get("DISPATCH_TEST_DATABASE_URL"), "a PostgreSQL server is required"
failures = []


def report(name, ok, detail=""):
    print("STEP", name, "ok" if ok else "FAILED", detail, flush=True)
    if not ok:
        failures.append(name)


def command(name, args, cwd, **extra):
    began = time.time()
    result = subprocess.run(args, cwd=cwd, env={**os.environ, **extra}, text=True, errors="replace",
                            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (out / (name + ".log")).write_text(result.stdout)
    return result, f"exit {result.returncode}, {time.time() - began:.0f} s"


def finish():
    print("DONE failures:", failures or "none", flush=True)
    raise SystemExit(bool(failures))


origin = subprocess.run(["git", "remote", "get-url", "origin"], cwd=root, text=True, capture_output=True).stdout.strip()
repository = work / "repository"
subprocess.run(["git", "init", "-q", str(repository)], check=True)
packages = {}
for name, commit in (("newer", NEWER), ("older", OLDER)):
    for index, url in enumerate(dict.fromkeys(filter(None, (origin, PUBLIC)))):
        result, took = command(f"fetch-{name}-{index}", ["git", "fetch", "-q", "--no-tags", "--depth=1", url, commit], repository)
        if result.returncode == 0:
            break
    tree = work / name
    if result.returncode == 0:
        result, took = command(f"checkout-{name}", ["git", "worktree", "add", "-q", "--detach", str(tree), commit], repository)
    if result.returncode != 0:
        report(f"checkout {name}", False, took + "\n" + result.stdout[-3000:])
        continue
    head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=tree, text=True).strip()
    packages[name] = tree / "packages/envoy"
    shutil.copy(source, packages[name] / "internal/dispatch/api" / source.name)
    library = subprocess.run(["go", "list", "-m", "github.com/reearth/ygo"], cwd=packages[name], text=True, capture_output=True)
    report(f"checkout {name}", head == commit, f"{head}; {library.stdout.strip()}")
if failures:
    finish()

for name, package in packages.items():
    result, took = command(f"vet-{name}", ["go", "vet", "-tags", "testhooks", "./internal/dispatch/api"], package)
    report(f"vet {name}", result.returncode == 0, took + ("" if result.returncode == 0 else "\n" + result.stdout[-6000:]))
if failures:
    finish()

DOCUMENTS = ("merged", "control")
for phase, program, previous in PHASES:
    name = f"phase {phase}, by the {program} program"
    if previous and not any((facts / f"{document}-{previous}-facts.json").is_file() for document in DOCUMENTS):
        report(name, False, f"not run: phase {previous} left no facts")
        continue
    result, took = command(f"phase-{phase}", ["go", "test", "-json", "-tags", "testhooks", "-count=1", "-timeout=1200s",
                                              "-run", f"^{TEST}$", "./internal/dispatch/api"], packages[program],
                           OLDER_RUN_PHASE=phase, OLDER_RUN_OUT=str(facts))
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
    text = "".join(text)
    (out / f"phase-{phase}.txt").write_text(text)
    wanted = [TEST, *(f"{TEST}/{document}" for document in DOCUMENTS)]
    ok = result.returncode == 0 and done == dict.fromkeys(wanted, "pass")
    report(name, ok, f"{took}; {done}")
    for line in text.splitlines():
        if any(marker in line for marker in MARKERS):
            print("   ", line.strip()[:1500], flush=True)
    if not ok:
        print(text[-12000:], flush=True)
finish()
