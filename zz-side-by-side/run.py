#!/usr/bin/env python3
"""Run from the checkout root, on a Job with its own PostgreSQL. The exit code says whether a step failed."""
import argparse, json, os, re, shutil, subprocess, tempfile, time
from pathlib import Path

RELEASES = ["aa4eb952116edd592e90481a8c79e8a7d04e64ee", "4a975a39f108a781a84707f06cb64d76455ab0c6"]
NEWER = "a38823c0b8912fcb108393d9943e499af9242743"
PUBLIC = "https://github.com/cybermonklabs/legion"
MANIFEST = "internal/dispatch/pmdoc/schema/blocks.json"
PAIR_LIMIT = 35 * 60
LARGE_LIMIT = 80 * 60
LARGE = {  # like a long release handover that is edited in small steps, and an agent's largest document with its longest history
    "handover": ["-filler", "104000", "-steps", "125", "-timed"],
    "limit": ["-filler", "1040000", "-history", "8200000", "-timed"],
}


def commit(value):
    if not re.fullmatch(r"[0-9a-f]{40}", value):
        raise argparse.ArgumentTypeError("want a commit of 40 hexadecimal digits")
    return value


parser = argparse.ArgumentParser()
parser.add_argument("--release", type=commit, action="append", help="a commit without the change; repeat it for another pair")
parser.add_argument("--newer", type=commit, default=NEWER, help="the commit with the change")
parser.add_argument("--large", action="store_true", help="run the large documents in place of the small ones, one pair after the other")
parser.add_argument("--only", choices=LARGE, action="append", help="with --large: one of the large documents; repeat it for another")
options = parser.parse_args()
releases = list(dict.fromkeys(options.release or RELEASES))

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
driver_source = Path(__file__).resolve().parent / "driver/main.go"
out = Path("/work/out/side-by-side")
shutil.rmtree(out, ignore_errors=True)
out.mkdir(parents=True)
Path("/work/tmp").mkdir(parents=True, exist_ok=True)
work = Path(tempfile.mkdtemp(prefix="side-by-side-", dir="/work/tmp"))
os.environ["TMPDIR"] = str(work / "tmp")
(work / "tmp").mkdir()
assert os.environ.get("LEGION_TEST_PG_DSN"), "a PostgreSQL server is required"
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
    print("DONE failures:", "; ".join(failures) or "none", flush=True)
    raise SystemExit(bool(failures))


def page_numbers(package):
    """The schema_version and schema_creatable a page of this build sends (web/src/features/doc/schema-creatable.ts)."""
    schema = json.loads((package / MANIFEST).read_text())
    creatable = 0

    def count(element):
        nonlocal creatable
        element = element or {}
        if (element.get("creatable_since") or 1) <= schema["version"]:
            creatable = max(creatable, element.get("since") or 1)

    for element in (schema.get("nodes") or []) + (schema.get("marks") or []) + schema["types"]:
        count(element)
    for kind in schema["types"]:
        attributes = kind.get("attributes") or {}
        for attribute in attributes.values() if isinstance(attributes, dict) else attributes:
            count(attribute)
            for choice in attribute.get("choices") or []:
                count((attribute.get("choice_versions") or {}).get(choice))
    return f"{schema['version']},{creatable}"


origin = subprocess.run(["git", "remote", "get-url", "origin"], cwd=root, text=True, capture_output=True).stdout.strip()
repository = work / "repository"
subprocess.run(["git", "init", "-q", str(repository)], check=True)
packages, programs, pages = {}, {}, {}
for sha in dict.fromkeys([options.newer, *releases]):
    short = sha[:12]
    for index, url in enumerate(dict.fromkeys(filter(None, (origin, PUBLIC)))):
        result, took = command(f"fetch-{short}-{index}", ["git", "fetch", "-q", "--no-tags", "--depth=1", url, sha], repository)
        if result.returncode == 0:
            break
    tree = work / short
    if result.returncode == 0:
        result, took = command(f"checkout-{short}", ["git", "worktree", "add", "-q", "--detach", str(tree), sha], repository)
    if result.returncode != 0:
        report(f"checkout {short}", False, took + "\n" + result.stdout[-3000:])
        continue
    head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=tree, text=True).strip()
    packages[sha] = tree / "packages/envoy"
    pages[sha] = page_numbers(packages[sha])
    report(f"checkout {short}", head == sha, f"{head}; a page sends schema_version,schema_creatable {pages[sha]}")
if failures:
    finish()

driver, package = work / "driver", packages[options.newer]
(package / "cmd/zz-side-by-side").mkdir()
shutil.copy(driver_source, package / "cmd/zz-side-by-side/main.go")
result, took = command("build-driver", ["go", "build", "-o", str(driver), "./cmd/zz-side-by-side"], package, CGO_ENABLED="0")
report("build the driver", result.returncode == 0, took + ("" if result.returncode == 0 else "\n" + result.stdout[-6000:]))
if failures:
    finish()

for sha, package in packages.items():
    programs[sha] = work / f"dispatch-{sha[:12]}"
    stamp = f"-X main.buildCommit={sha} -X github.com/sjawhar/envoy/internal/buildversion.commit={sha}"
    result, took = command(f"build-{sha[:12]}", ["go", "build", "-ldflags", stamp, "-o", str(programs[sha]), "./cmd/dispatch"], package, CGO_ENABLED="0")
    report(f"build {sha[:12]}", result.returncode == 0, took + ("" if result.returncode == 0 else "\n" + result.stdout[-6000:]))
if failures:
    finish()

processor = {line.split(":")[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines() if line.startswith("model name")}
print(f"LOG processor {', '.join(processor)}, {os.cpu_count()} in the machine", flush=True)


def begin(label, release, arguments):
    print(f"LOG {label}: the release is {release} and the newer server {options.newer}", flush=True)
    kept = out / label
    kept.mkdir()
    # Each driver prints whole lines, so the pairs can share this output.
    return label, time.time(), subprocess.Popen([
        str(driver), "-label", label, "-out", str(kept), "-database", "side_by_side_" + label.replace("-", "_"),
        "-release", str(programs[release]), "-release-page", pages[release],
        "-newer", str(programs[options.newer]), "-newer-page", pages[options.newer], *arguments,
    ], cwd=work, stdin=subprocess.DEVNULL, stderr=subprocess.STDOUT)


def end(label, began, process, limit):
    try:
        code = process.wait(max(1, began + limit - time.time()))
        report(label, code == 0, f"exit {code}, {time.time() - began:.0f} s")
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait()
        report(label, False, f"stopped after {limit} s")


if options.large:
    # One at a time, because each pair measures times.
    for number, release in enumerate(releases, 1):
        for name in options.only or LARGE:
            arguments = LARGE[name]
            end(*begin(f"{name}-{number}", release, arguments), LARGE_LIMIT)
else:
    for pair in [begin(f"pair-{number}", release, []) for number, release in enumerate(releases, 1)]:
        end(*pair, PAIR_LIMIT)
finish()
