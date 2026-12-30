#!/usr/bin/env python3
"""Run from the checkout root, on a Job with its own PostgreSQL. Every step runs; the exit code says whether one failed."""
import json, os, subprocess, time
from pathlib import Path

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
package = root / "packages/envoy"
out = Path("/work/out/join17")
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


def whole(name, where):
    result, took = command(name, ["go", "test", "-json", "-tags", "testhooks", "-count=1", "-timeout=3000s", where])
    done, text = {}, {}
    for line in result.stdout.splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            text.setdefault("", []).append(line + "\n")
            continue
        text.setdefault(event.get("Test", ""), []).append(event.get("Output", ""))
        if event.get("Test") and event["Action"] in {"run", "pass", "fail", "skip"}:
            done[event["Test"]] = event["Action"]
    bad = [test for test, action in done.items() if action not in {"pass", "skip"}]
    skipped = [test for test, action in done.items() if action == "skip"]
    report(name, result.returncode == 0 and bool(done) and not bad, f"{took}; {len(done)} tests and subtests, {len(skipped)} skipped={skipped[:12]}, not passed={bad}")
    for test in (["", *bad][:14] if bad or result.returncode else []):
        print("----", test, "\n", "".join(text.get(test, []))[-3000:])


result, took = command("gofmt", ["gofmt", "-l", *[path for path in CHANGED if (package / path).is_file()]])
report("gofmt", result.returncode == 0 and not result.stdout.strip(), f"{took}, {len(CHANGED)} files {result.stdout}")
ROUTES = "./internal/dispatch/api/..."
result, took = command("vet", ["go", "vet", "-tags", "testhooks", ROUTES, "./internal/dispatch/docs/...", "./internal/dispatch/pmdoc/..."])
report("vet", result.returncode == 0, took + "\n" + result.stdout[-6000:])
result, took = command("vet-production", ["go", "vet", "./cmd/dispatch", "./internal/dispatch/api/...", "./internal/dispatch/docs/...", "./internal/dispatch/pmdoc/..."])
report("vet-production", result.returncode == 0, took + "\n" + result.stdout[-6000:])
if failures:
    raise SystemExit("format or vet failed; nothing else ran")
whole("documents", "./internal/dispatch/api/tests/documents")
whole("docs", "./internal/dispatch/docs")
whole("pmdoc", "./internal/dispatch/pmdoc")
result, took = command("often-trial", ["bash", "scripts/edit-time.sh", "any", "blocks", "1", "often"])
lines = [line for line in result.stdout.splitlines() if line.startswith(("processor", "MEDIAN", "NOT-JUDGED", "EDIT ", "CONTROL"))]
report("one trial of the line that is written often", result.returncode == 0 and any("operation=often" in line for line in lines), took + "\n" + "\n".join(lines[:30]))
result, took = command("openapi", ["go", "run", "./cmd/dispatch", "openapi"])
report("openapi", result.returncode == 0, took + "\n" + result.stdout[-1500:])
result, took = command("openapi-clean", ["git", "status", "--porcelain", "--untracked-files=no"], cwd=root)
report("the OpenAPI files are what the routes generate", result.returncode == 0 and not result.stdout.strip(), result.stdout[-3000:])
print("DONE failures:", failures or "none")
raise SystemExit(bool(failures))
