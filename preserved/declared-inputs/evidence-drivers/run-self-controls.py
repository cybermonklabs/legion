#!/usr/bin/env python3
"""Run synthetic verifier controls only; no target execution or CI proof is produced."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys


HERE = Path(__file__).resolve().parent
BASE = "abc7d87cc9895afeb52951022a883f3075caaa26"
ORIGINAL_SHA256 = "a64a3052949b1fd323db792a2e142b8a8acf7bfd8e9e503058e96b45f6ef8452"
FIRST = "//packages/envoy/scripts:e2e_refill"
OTHER = "//.github/scripts:check_private_names_port_test"
LAST = "//packages/envoy/internal/dispatch/pmdoc/gen:differential_test"
OUTSIDE = "//synthetic-control:outside-list"
PARSING = "//.github/ci/jobs:envoy-e2e-local_steps"
RETIRED = {
    "envoy": "//packages/envoy/scripts:e2e_local_test",
    "nats": "//scripts/e2e/lib:bun_test_nats_image",
}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True, type=Path)
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--list", type=Path, default=HERE / "list-v5.raw", dest="list_path")
    parser.add_argument("--original", type=Path, default=HERE / "declared_input_inventory.v1.py")
    parser.add_argument("--matched-base", default=BASE)
    args = parser.parse_args(argv)
    tmpdir = os.environ.get("TMPDIR")
    if not tmpdir:
        parser.error("TMPDIR must name the preparation scratch filesystem")
    out = args.out.resolve()
    if not args.out.is_absolute() or not out.is_relative_to(Path(tmpdir).resolve()):
        parser.error("--out must be an absolute directory below TMPDIR")
    if out.exists() and any(out.iterdir()):
        parser.error("--out must be empty; use mktemp -d below TMPDIR")
    if not args.repo.is_absolute() or not args.repo.is_dir():
        parser.error("--repo must be an absolute existing read-only repository directory")
    try:
        original_digest = hashlib.sha256(args.original.read_bytes()).hexdigest()
    except OSError as error:
        parser.error(str(error))
    if original_digest != ORIGINAL_SHA256:
        parser.error(f"saved original SHA256 differs: {original_digest}")
    out.mkdir(parents=True, exist_ok=True)
    fixtures = out / "inputs"
    verifier = HERE / "declared_input_inventory.py"
    checks = []
    failures = []
    env = dict(os.environ, PYTHONDONTWRITEBYTECODE="1")

    def expect(condition, message):
        if not condition:
            failures.append(message)
            print(f"FAIL: {message}")

    def invoke(name, command, expected_exit):
        command = [str(part) for part in command]
        print(f"$ {shlex.join(command)}", flush=True)
        completed = subprocess.run(command, capture_output=True, text=True, encoding="utf-8",
                                   errors="backslashreplace", timeout=90, env=env, check=False)
        checks.append({"name": name, "command": command, "expected_exit": expected_exit,
                       "exit_code": completed.returncode, "stdout": completed.stdout, "stderr": completed.stderr})
        expect(completed.returncode == expected_exit,
               f"{name}: expected exit {expected_exit}, got {completed.returncode}; {completed.stderr}")
        print(f"{name}: exit {completed.returncode} (expected {expected_exit})")
        return completed

    invoke("materialize-synthetic-controls", [sys.executable, "-B", HERE / "synthetic_driver_controls.py",
           "--list", args.list_path, "--matched-base", args.matched_base, "--out", fixtures], 0)

    def read_report(name):
        try:
            return json.loads((out / f"{name}.report.json").read_text(encoding="utf-8"))
        except (OSError, ValueError) as error:
            expect(False, f"{name}: missing or invalid report: {error}")
            return {}

    def issue_text(report):
        messages = list(report.get("input_errors", []))
        for section in ("partition", "source_audit", "declarations", "runtime", "retirements"):
            messages.extend(report.get(section, {}).get("issues", []))
        return "\n".join(messages)

    def case(name, expected_exit, *, proof="declarations", inventory="declared", partition="valid", pr="pr1",
             observed=None, retirements=None, listing=None, needles=()):
        command = [sys.executable, "-B", verifier, "--list", listing or args.list_path,
                   "--partition", fixtures / f"partition-{partition}.synthetic.json", "--pr", pr,
                   "--inventory", fixtures / f"inventory-{inventory}.synthetic.json", "--require", proof,
                   "--report", out / f"{name}.report.json"]
        if observed is not None:
            command.extend(["--observed", fixtures / f"observed-{observed}.synthetic.json"])
        if retirements is not None:
            command.extend(["--retirements", fixtures / f"retirements-{retirements}.synthetic.json",
                            "--repo", args.repo, "--matched-base", args.matched_base])
        invoke(name, command, expected_exit)
        report = read_report(name)
        expect(report.get("satisfied") is (expected_exit == 0), f"{name}: wrong satisfied state")
        for needle in needles:
            expect(needle in issue_text(report), f"{name}: refusal does not name {needle!r}")
        return report

    original_name = "original-rejects-list-v5"
    invoke(original_name, [sys.executable, "-B", args.original, "--list", args.list_path,
           "--inventory", fixtures / "inventory-all-declared.synthetic.json", "--require", "source-audit",
           "--report", out / f"{original_name}.report.json"], 2)
    expect("expected 92 retained LIST rows, got 96" in issue_text(read_report(original_name)),
           "original verifier did not reproduce its 92-row LIST refusal")

    source = case("selected-source", 0, proof="source-audit")
    declared = case("selected-declarations", 0)
    second = case("other-selected-declarations", 0, pr="pr2", inventory="pr2-declared")
    for name, report, count in (("selected-source", source, 9), ("selected-declarations", declared, 9),
                                ("other-selected-declarations", second, 87)):
        expect(report.get("partition", {}).get("complete") is True, f"{name}: partition not complete")
        expect(len(report.get("partition", {}).get("rows", [])) == count, f"{name}: selected ROWS count differs")
        expect(len(report.get("expected_executions", [])) == count, f"{name}: selected execution count differs")
        expect(report.get("runtime_pass") is False, f"{name}: source fixture claimed runtime pass")
    case("no-observations", 1, proof="runtime", needles=("no observed configured-execution records supplied",))
    for partition, needles in (
        ("missing", (LAST, "missing")),
        ("overlap", (FIRST, "pr1", "pr2", "overlap")),
        ("duplicate", (FIRST, "duplicate")),
        ("outside", (OUTSIDE, "outside")),
        ("empty-selected", ("pr1", "empty")),
        ("empty-other", ("pr3", "empty")),
    ):
        case(f"partition-{partition}", 1, partition=partition, needles=needles)
    case("unknown-selected-pr", 2, pr="unknown-pr", needles=("unknown-pr",))
    case("empty-selected-pr-name", 2, pr="", needles=("--pr",))
    case("duplicate-pr-key", 2, partition="duplicate-key", needles=("duplicate JSON key", "pr1"))
    case("list-v4-refused", 2, listing=HERE / "list-v4.raw", needles=("expected 96 retained LIST rows, got 92",))
    case("unreviewed-list-refused", 2, listing=fixtures / "list-unreviewed.synthetic.json", needles=("reviewed LIST v5",))
    case("duplicate-list-refused", 2, listing=fixtures / "list-duplicate.synthetic.json", needles=("duplicate label", OTHER))
    case("base-source-recorded", 0, proof="source-audit", inventory="base-undeclared")
    case("base-undeclared-refused", 1, inventory="base-undeclared", needles=(FIRST, "undeclared"))
    for inventory, needle in (
        ("missing-label", "missing source inventory"),
        ("unobserved", "unobserved"),
        ("unknown-configuration", "unknown identity"),
        ("missing-configuration", "configurations"),
        ("missing-execution", "executions"),
        ("missing-input", "inputs"),
    ):
        case(f"source-{inventory}", 1, proof="source-audit", inventory=inventory, needles=(FIRST, needle))
    case("source-other-pr-refused", 1, inventory="other-pr", needles=(OTHER, "selected PR ROWS"))

    multi = case("source-multiple-occurrences", 0, inventory="multiple-occurrences")
    expected_first = [
        ("linux-arm64", "ci", 1, 1, 1, 1),
        ("linux-arm64", "ci", 2, 1, 1, 1),
        ("linux-arm64", "ci", 1, 2, 1, 1),
        ("linux-arm64", "ci", 1, 1, 2, 1),
        ("linux-arm64", "ci", 1, 1, 1, 2),
        ("linux-x86_64", "ci-race", 1, 1, 1, 1),
    ]
    fields = ("platform", "configuration", "run", "shard", "attempt", "occurrence")
    actual_first = [tuple(row.get(field) for field in fields) for row in multi.get("expected_executions", [])
                    if row.get("label") == FIRST]
    expect(actual_first == expected_first and len(multi.get("expected_executions", [])) == 14,
           "source-multiple-occurrences: configuration/run/shard/attempt/occurrence rows changed")

    def preserved(report, name, count):
        runtime = report.get("runtime", {})
        records = runtime.get("executions", []) + runtime.get("context_records", [])
        expect(len(records) == count, f"{name}: records were lost or deduplicated")
        for row in records:
            lines = Path(row["file"]).read_bytes().decode("utf-8").splitlines(keepends=True)
            raw = lines[row["line"] - 1]
            expect(row.get("raw") == raw and row.get("record") == json.loads(raw),
                   f"{name}: raw collector line or parsed record changed at {row.get('line')}")

    synthetic = case("runtime-synthetic-refused", 1, proof="runtime", observed="synthetic-flagged",
                     needles=("synthetic",))
    preserved(synthetic, "runtime-synthetic-refused", 98)
    raw_lines = case("runtime-raw-lines-refused", 1, proof="runtime", observed="raw-lines", needles=("synthetic",))
    preserved(raw_lines, "runtime-raw-lines-refused", 9)
    runtime = synthetic.get("runtime", {})
    expect(len(runtime.get("executions", [])) == 9 and len(runtime.get("context_records", [])) == 89,
           "runtime-synthetic-refused: labels outside selected ROWS were demanded or discarded")
    contexts = runtime.get("context_records", [])
    expect(any(row.get("record", {}).get("id", {}).get("label") == PARSING and "parsing-only" in row.get("reason", "")
               for row in contexts), "parsing-only collector context was treated as execution")
    for observed, needle in (
        ("reused-local", "reused-local"),
        ("reused-remote", "reused-remote"),
        ("failed", "FAILED"),
        ("duplicate-occurrence", "unexpected configured execution"),
        ("missing-execution", "missing configured execution"),
        ("unknown-configuration", "unknown identity"),
        ("unknown-capture-configuration", "unknown identity"),
        ("multiple-opaque-configurations", "multiple opaque BEP configurations"),
        ("incomplete", "completeness"),
        ("producer-failed", "producer exit"),
        ("empty", "empty collector records"),
        ("unsupported-collector", "historical"),
        ("duplicate-file", "supplied twice"),
    ):
        report = case(f"runtime-{observed}-refused", 1, proof="runtime", observed=observed, needles=(needle,))
        if observed in ("reused-local", "reused-remote", "failed", "duplicate-occurrence"):
            preserved(report, observed, 98 if observed.startswith("reused-") else 10 if observed == "duplicate-occurrence" else 9)
        if observed == "duplicate-occurrence":
            expect(any(row.get("label") == FIRST and row.get("occurrence") == 2
                       for row in report.get("runtime", {}).get("unexpected", [])),
                   "duplicate observed occurrence did not remain an unexpected numbered occurrence")
    observed_multi = case("runtime-multiple-occurrences-refused", 1, proof="runtime", inventory="multiple-occurrences",
                          observed="multiple-occurrences", needles=("synthetic", "ci-race", "missing configured execution"))
    preserved(observed_multi, "runtime-multiple-occurrences-refused", 13)
    actual = [tuple(row.get(field) for field in fields) for row in observed_multi.get("runtime", {}).get("executions", [])
              if row.get("label") == FIRST]
    expect(actual == expected_first[:5], "observed run/shard/attempt/occurrence rows changed")

    retirement = case("retirements-valid", 0, retirements="valid")
    retired = retirement.get("retirements", {})
    populations = retired.get("populations", {})
    expect(len(retired.get("rows", [])) == 98 and len(populations.get("original_retained", [])) == 92
           and len(populations.get("v5_additions", [])) == 4 and len(populations.get("retired", [])) == 2,
           "retirement reconciliation did not account for original 94 plus four additions")
    expect((retired.get("ancestry") or {}).get("returncode") == 0, "retirement ancestry was not observed with exit 0")
    for suffix, label in RETIRED.items():
        for kind in ("missing", "passed", "altered", "parsing-only", "replacement", "wrong-commit"):
            case(f"retirements-{kind}-{suffix}", 1, retirements=f"{kind}-{suffix}", needles=(label,))
    case("retirements-parsing-row", 1, retirements="parsing-row", needles=(PARSING, "parsing-only"))

    summary = {"notice": "SYNTHETIC VERIFIER SELF-CONTROLS ONLY; NO TARGET RUNTIME OR FINAL-HEAD PASS",
               "original_sha256": original_digest, "checks": checks, "failures": failures,
               "passed": not failures}
    (out / "self-controls.json").write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")
    print(f"{len(checks)} commands; {len(failures)} failed expectations; reports: {out}")
    print(summary["notice"])
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
