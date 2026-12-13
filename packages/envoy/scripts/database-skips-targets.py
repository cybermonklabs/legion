#!/usr/bin/env python3
"""database-skips.sh --report over each Go test target of one package of packages/envoy whose
test.log a directory of Bazel test logs holds, each read with the target's own -test.run and
-test.skip.

Usage: packages/envoy/scripts/database-skips-targets.py <directory> <package>

<package> is the package's directory under packages/envoy (internal/dispatch/api). Each
.../testlogs/packages/envoy/<package>/<target>/test.log under <directory>, as
.github/actions/bazel-test uploads a leg's logs, is converted with `go tool test2json` and read by
database-skips.sh --report over ./<package>/, with -run= and -skip= the target's -test.run and
-test.skip: its args as `bazel query` reads them, through bazel/bazel_patterns.py's flag_value. It
prints each target's label before that target's count, and exits 1 when a count fails, a query
fails, or <directory> holds no test.log of the package. BAZEL names the Bazel command (default:
bazel). Its harness is control 7 of database-skips.test.sh.
"""
import json
import subprocess
import sys
import tempfile
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parent
ENVOY = SCRIPTS.parent
sys.dont_write_bytecode = True
sys.path.insert(0, str(ENVOY.parents[1] / "bazel"))
import bazel_patterns  # noqa: E402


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
    logs = sorted(directory.glob(f"**/testlogs/packages/envoy/{package}/*/test.log"), key=str)
    if not logs:
        print(f"::error::database-skips-targets: {directory} holds no test.log of packages/envoy/{package}",
              file=sys.stderr)
        return 1
    status = 0
    with tempfile.TemporaryDirectory() as work:
        for log in logs:
            label = f"//packages/envoy/{package}:{log.parent.name}"
            print(f"database-skips-targets: {label}", flush=True)
            events = Path(work) / f"{log.parent.name}.jsonl"
            with log.open("rb") as source, events.open("wb") as sink:
                subprocess.run(["go", "tool", "test2json", "-p", f"{module}/{package}"],
                               stdin=source, stdout=sink, check=True)
            try:
                args = args_of(label)
            except bazel_patterns.QueryFailed as error:
                print(f"::error::database-skips-targets: {error}", file=sys.stderr)
                status = 1
                continue
            selection = [f"-{flag[len('-test.'):]}={value}" for flag in ("-test.run", "-test.skip")
                         if (value := bazel_patterns.flag_value(args, flag)) is not None]
            counted = subprocess.run([str(SCRIPTS / "database-skips.sh"), "--report", str(events),
                                      *selection, f"./{package}/"])
            if counted.returncode != 0:
                status = 1
    return status


if __name__ == "__main__":
    sys.exit(main())
