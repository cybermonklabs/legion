#!/usr/bin/env python3
"""database-skips.sh --report over each Go test target of one package of packages/envoy whose
BEP test results a directory of Bazel artifacts holds, each read with the target's own -test.run
and -test.skip.

Usage: packages/envoy/scripts/database-skips-targets.py <directory> <package>

<package> is the package's directory under packages/envoy (internal/dispatch/api). Each leg root
holding `bep.json` under <directory>, as .github/actions/bazel-test uploads it, is read with
.github/scripts/bazel-go-test-events.py's `results`, keeping the last attempt of each shard per
(label, configuration, run). Each group's copied test.log files are converted with
`go tool test2json` and read by database-skips.sh --report over ./<package>/, with -run= and
-skip= the target's -test.run and -test.skip: its args as `bazel query` reads them, through
bazel/bazel_patterns.py's flag_value. It prints each target's label before that target's count,
and exits 1 when a count fails, a query fails, a copied test.log is missing, or <directory> holds
no BEP Go test result of the package. BAZEL names the Bazel command (default: bazel).
"""
import importlib.util
import json
import subprocess
import sys
import tempfile
from collections import defaultdict
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parent
ENVOY = SCRIPTS.parent
ROOT = ENVOY.parents[1]
sys.dont_write_bytecode = True
sys.path.insert(0, str(ROOT / "bazel"))
import bazel_patterns  # noqa: E402


def _load_events_helper():
    spec = importlib.util.spec_from_file_location(
        "bazel_go_test_events", ROOT / ".github/scripts/bazel-go-test-events.py"
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module

def args_of(label):
    """The args attribute of the rule `label` names, as bazel query prints it."""
    for line in bazel_patterns.query(label, output="streamed_jsonproto"):
        for attribute in (json.loads(line).get("rule") or {}).get("attribute", []):
            if attribute.get("name") == "args":
                return attribute.get("stringListValue", [])
    return []


def main():
    if len(sys.argv) != 3:
        raise SystemExit("usage: database-skips-targets.py <directory> <package>")
    directory, package = Path(sys.argv[1]), sys.argv[2].strip("/")
    module = next(line.split()[1] for line in (ENVOY / "go.mod").read_text().splitlines()
                  if line.startswith("module "))
    helper = _load_events_helper()
    prefix = f"//packages/envoy/{package}:"
    # Group by (leg_dir, label, configuration_id, run) -> {shard: (attempt, row)}.
    groups = defaultdict(dict)
    for bep in sorted(directory.rglob("bep.json"), key=str):
        configured, rows = helper.results(bep.parent)
        for row in rows:
            ident = row["identity"]
            label = ident.get("label", "")
            if label not in configured or not label.startswith(prefix):
                continue
            config_id = (ident.get("configuration") or {}).get("id") or ""
            run_num = ident.get("run", 1)
            shard = ident.get("shard", 1)
            attempt = ident.get("attempt", 1)
            key = (bep.parent, label, config_id, run_num)
            if attempt >= groups[key].get(shard, (-1, None))[0]:
                groups[key][shard] = (attempt, row)
    if not groups:
        print(f"::error::database-skips-targets: {directory} holds no BEP Go test result of packages/envoy/{package}",
              file=sys.stderr)
        return 1
    status = 0
    args_cache = {}
    with tempfile.TemporaryDirectory() as work:
        for index, (key, shards) in enumerate(sorted(groups.items(), key=lambda item: tuple(map(str, item[0])))):
            _, label, config_id, run_num = key
            print(f"database-skips-targets: {label}", flush=True)
            selected_rows = [row for _, (_, row) in sorted(shards.items())]
            missing = [row["copy"] for row in selected_rows if not row["copy"].is_file()]
            if missing:
                for path in missing:
                    print(f"::error::database-skips-targets: missing copied test.log {path} for {label} "
                          f"(config={config_id}, run={run_num})", file=sys.stderr)
                status = 1
                continue
            events = Path(work) / f"events-{index}.jsonl"
            with events.open("wb") as sink:
                for row in selected_rows:
                    with row["copy"].open("rb") as source:
                        subprocess.run(["go", "tool", "test2json", "-p", f"{module}/{package}"],
                                       stdin=source, stdout=sink, check=True)
            if label not in args_cache:
                try:
                    args_cache[label] = args_of(label)
                except bazel_patterns.QueryFailed as error:
                    print(f"::error::database-skips-targets: {error}", file=sys.stderr)
                    status = 1
                    continue
            selection = [f"-{flag[len('-test.'):]}={value}" for flag in ("-test.run", "-test.skip")
                         if (value := bazel_patterns.flag_value(args_cache[label], flag)) is not None]
            counted = subprocess.run([str(SCRIPTS / "database-skips.sh"), "--report", str(events),
                                      *selection, f"./{package}/"])
            if counted.returncode != 0:
                status = 1
    return status


if __name__ == "__main__":
    sys.exit(main())
