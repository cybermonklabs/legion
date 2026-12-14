#!/usr/bin/env python3
import hashlib
import json
import os
import shlex
import shutil
import signal
import subprocess
import sys
import time
from pathlib import Path
from urllib.parse import urlsplit

CURRENT = "8443166bacb002abb3f6103cb5410c693c9e14f0"
PREVIOUS = "bd820770ac4475b2a67483b2efa509722a8e97ec"
WITNESS = "d7629db3472385a5a6a82fff80b6fe4160911414"
SOURCE_SHA = "e08e3d330bd75f9e312eb1f700e208434c77c6e8609ad33cd33a18e621176408"
DEFAULT_SHA = "70f4a6d1488b38729ddf808b0c7e35174ce303b3161a1f45c32c3d5ce659ff15"
# Diagnosis of the restore route's settlement precondition at d7629db3, not the witness of record:
# row A of shard 0 only, with diag-witness.go (the frozen witness plus diag.patch's log lines).
ROWS = ("TestAWriterChangeCrossesWhileBothBuildsServe",)
HERE = Path(__file__).resolve().parent
ROOT = Path("/work/src")
OUT = Path("/work/out")
WORK = Path("/work/tmp/witness-diag2")
ENV = os.environ.copy()


def digest(path):
    with path.open("rb") as handle:
        return hashlib.file_digest(handle, "sha256").hexdigest()


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n")


def command(label, argv, cwd=ROOT, seconds=2700, env=None):
    base = OUT / label
    base.parent.mkdir(parents=True, exist_ok=True)
    started = time.time()
    record = {"label": label, "argv": list(map(str, argv)), "cwd": str(cwd), "timeout_seconds": seconds, "started_unix": started}
    write_json(Path(str(base) + ".command.json"), record)
    print(f"starting {label}: {shlex.join(record['argv'])}", flush=True)
    with Path(str(base) + ".stdout").open("wb") as stdout, Path(str(base) + ".stderr").open("wb") as stderr:
        process = subprocess.Popen(record["argv"], cwd=cwd, env=ENV if env is None else env, stdout=stdout, stderr=stderr, start_new_session=True)
        try:
            native = process.wait(timeout=seconds)
            timed_out = False
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGKILL)
            native = process.wait()
            timed_out = True
    record.update(native_exit=native, timed_out=timed_out, elapsed_seconds=time.time() - started)
    write_json(Path(str(base) + ".command.json"), record)
    Path(str(base) + ".exit").write_text(str(native) + "\n")
    print(f"finished {label}: native_exit={native} timed_out={timed_out}", flush=True)
    return native


def require(label, argv, **kwargs):
    code = command(label, argv, **kwargs)
    if code:
        raise RuntimeError(f"prerequisite {label} failed with native exit {code}; no witness rows may start")
    return Path(str(OUT / label) + ".stdout").read_text().strip()


def verify_stage():
    entries = []
    for line in (HERE / "SHA256SUMS").read_text().splitlines():
        expected, name = line.split("  ", 1)
        path = HERE / name
        if path.is_symlink() or not path.is_file() or not path.resolve().is_relative_to(HERE):
            raise ValueError(f"invalid staged file {name}")
        actual = digest(path)
        entries.append({"path": name, "expected": expected, "actual": actual})
        if actual != expected:
            raise ValueError(f"staged digest mismatch: {name}")
    if digest(HERE / "twobuild_writer_transition_test.go") != SOURCE_SHA or digest(HERE / "upstream-inputs.json") != DEFAULT_SHA:
        raise ValueError("shared witness provenance mismatch")
    write_json(OUT / "staged-digests.json", entries)
    shutil.copytree(HERE, OUT / "staging")


def main():
    if Path.cwd().resolve() != ROOT or os.environ.get("RT_ROOT") != str(ROOT):
        raise ValueError("run only in the deployment runner's disposable /work/src checkout")
    OUT.mkdir(exist_ok=True)
    WORK.mkdir(parents=True, exist_ok=False)
    verify_stage()
    actual = require("prerequisites/checkout-head", ["git", "rev-parse", "HEAD"])
    if actual != CURRENT:
        raise ValueError(f"actual checkout {actual} differs from required current {CURRENT}")
    dsn = ENV.get("DISPATCH_TEST_DATABASE_URL", "")
    if not dsn or dsn != ENV.get("LEGION_TEST_PG_DSN") or urlsplit(dsn).hostname not in ("127.0.0.1", "localhost", "::1"):
        raise ValueError("the runner must supply its isolated loopback PostgreSQL DSN, never the sessions database")
    require("prerequisites/clean-checkout", ["git", "diff", "--exit-code", "HEAD", "--"])
    require("prerequisites/history", ["git", "fetch", "--filter=blob:none", "--shallow-since=2026-11-10", "origin", CURRENT, PREVIOUS, WITNESS, "+refs/tags/legion-envoy-v30.11.0:refs/tags/legion-envoy-v30.11.0"], seconds=600)
    require("prerequisites/previous-ancestor", ["git", "merge-base", "--is-ancestor", PREVIOUS, "HEAD"])
    require("prerequisites/release-floor", ["git", "merge-base", "--is-ancestor", "legion-envoy-v30.11.0", PREVIOUS])
    require("prerequisites/witness-source", ["git", "show", f"{WITNESS}:packages/envoy/cmd/dispatch/twobuild_writer_transition_test.go"])
    if digest(OUT / "prerequisites/witness-source.stdout") != SOURCE_SHA:
        raise ValueError("source fetched from the witness commit differs from the frozen source")
    ENV["WITNESS_LLVM_DIR"] = str(WORK / "llvm")
    require("prerequisites/llvm", ["bash", HERE / "fetch-llvm.sh"], seconds=1200)
    for suffix in ("index.json", "manifest.json"):
        shutil.copy2(WORK / f"llvm.{suffix}", OUT / f"llvm.{suffix}")
    ENV.update(CGO_ENABLED="1", CC=str(WORK / "llvm/bin/clang"), CXX=str(WORK / "llvm/bin/clang++"), CGO_CXXFLAGS="-O2 -g -nostdinc++", CGO_LDFLAGS="-O2 -g -fuse-ld=lld -nostdlib++")
    require("prerequisites/tool-versions", ["bash", "-c", "bun --version && go version && git --version && node --version"])
    require("prerequisites/install", ["bun", "install", "--frozen-lockfile", "--ignore-scripts"])
    require("prerequisites/current-engine", ["bun", "packages/proof-editor/scripts/build-engine-bundle.ts"])
    source = ROOT / "packages/envoy/cmd/dispatch/twobuild_writer_transition_test.go"
    helper = ROOT / "packages/proof-editor/tests/zz-witness-writings.test.ts"
    if source.exists() or helper.exists():
        raise ValueError("the disposable source already holds a witness injection path")
    shutil.copy2(HERE / "diag-witness.go", source)
    shutil.copy2(HERE / "frozen/zz-witness-writings.test.ts", helper)
    capture_env = ENV | {"WITNESS_SEEDS": str(HERE / "frozen/seeds.jsonl"), "WITNESS_WRITINGS": str(OUT / "writings-current-8443166b.jsonl")}
    require("prerequisites/current-writers", ["bun", "test", "tests/zz-witness-writings.test.ts"], cwd=ROOT / "packages/proof-editor", seconds=2100, env=capture_env)
    inputs = OUT / "inputs"
    inputs.mkdir()
    require("prerequisites/assemble", ["python3", HERE / "prepare-inputs.py", HERE / "frozen", OUT / "writings-current-8443166b.jsonl", inputs, actual])
    previous = WORK / "dispatch-previous"
    require("prerequisites/previous-build", ["bash", "packages/envoy/scripts/build-dispatch-build.sh", "--commit", PREVIOUS, "--out", previous, "--receipt", OUT / "previous-build.receipt"], seconds=3600)
    if (previous / "COMMIT").read_text().strip() != PREVIOUS:
        raise ValueError("earlier build COMMIT differs from requested earlier source")
    ENV["DISPATCH_PREVIOUS_BUILD"] = str(previous)
    require("prerequisites/witness-vet", ["go", "vet", "-tags", "twobuild", "./cmd/dispatch"], cwd=ROOT / "packages/envoy", seconds=1800)
    write_json(OUT / "identities.json", {"checkout": actual, "current": actual, "previous_requested": PREVIOUS, "previous_COMMIT": (previous / "COMMIT").read_text().strip(), "witness_commit": WITNESS, "witness_sha256": digest(source), "engine_sha256": digest(ROOT / "packages/envoy/internal/dispatch/mdengine/engine.js"), "earlier_server_sha256": digest(previous / "envoy-dispatch"), "earlier_cli_sha256": digest(previous / "dispatch.js"), "GOCACHE": ENV.get("GOCACHE"), "GOMODCACHE": ENV.get("GOMODCACHE"), "CC": ENV["CC"], "CXX": ENV["CXX"], "CGO_ENABLED": ENV["CGO_ENABLED"], "CGO_CXXFLAGS": ENV["CGO_CXXFLAGS"], "CGO_LDFLAGS": ENV["CGO_LDFLAGS"], "caveat": "scratch witness injection; current native server is built by the unchanged harness per test process, using one shared Go compilation cache"})
    require("prerequisites/injected-tree", ["git", "status", "--porcelain=v1", "--untracked-files=all"])
    code = 0
    for shard in range(1):
        for row in ROWS:
            label = f"rows/shard-{shard}/{row}"
            evidence = OUT / f"consumption/shard-{shard}/{row}"
            evidence.mkdir(parents=True)
            row_env = ENV | {"DISPATCH_WRITER_TRANSITION_INPUTS": str(inputs / f"shard-{shard}.json"), "EVIDENCE_DIR": str(evidence)}
            native = command(label, ["go", "test", "-json", "-tags", "twobuild", "-count=1", "-timeout", "90m", "-run", f"^{row}$", "./cmd/dispatch"], cwd=ROOT / "packages/envoy", seconds=5700, env=row_env)
            shutil.move(str(OUT / f"{label}.stdout"), str(OUT / f"{label}.jsonl"))
            if native != 0:
                code = 1
    return code


if __name__ == "__main__":
    code = 1
    try:
        code = main()
    except Exception as error:
        OUT.mkdir(exist_ok=True)
        (OUT / "prerequisite-failure.txt").write_text(f"{type(error).__name__}: {error}\n")
        print(f"witness configuration failed: {error}", file=sys.stderr, flush=True)
    finally:
        if OUT.is_dir():
            (OUT / "configuration.exit").write_text(str(code) + "\n")
            files = sorted(path for path in OUT.rglob("*") if path.is_file() and path.name != "SHA256SUMS")
            (OUT / "SHA256SUMS").write_text("".join(f"{digest(path)}  {path.relative_to(OUT)}\n" for path in files))
    sys.exit(code)
