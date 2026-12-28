#!/usr/bin/env python3
"""Shows that `by_hand.py` can fail: it passes with the plug-in, and with each fault of `programs/planted.lean` the check
that is there for that fault fails.

    controls.py --plugin PROGRAM --planted PROGRAM --work DIR --toolchain DIR --cache DIR [--wrap COMMAND]
"""

import argparse
import pathlib
import subprocess
import sys

HERE = pathlib.Path(__file__).resolve().parent

# the fault: the check that has to find it
FAULTS = {
    "order": "so what the module sees must show their order",
    "flags": "so what the module sees must show how each is imported",
    "code": "so what the module sees must show the record of that module",
    "empty": "so what the module sees must show it (test 1)",
    "deaf": "so an answer for all from before the import was compiled must not be used after it (test 11)",
    "stale": "nor must one that is kept as long as the records are the same",
    "still": "and so must the graph, on which that rests",
    "blind": "and that changes with a theorem that it never asked for",
    "shared": "an answer for one module is not given to another (test 5)",
    "unwaited": "the line that a module ended comes after the time of its last write",
}


def by_hand(options, plugin):
    command = [sys.executable, HERE / "by_hand.py", "--plugin", plugin]
    for name in ("work", "toolchain", "cache", "wrap"):
        command += [f"--{name}", getattr(options, name)]
    return subprocess.run(command, capture_output=True, text=True, check=False)


def failed(options, plugin):
    """The checks that fail with this plug-in, or None if the test did not come to its end."""
    done = by_hand(options, plugin)
    lines = done.stdout.splitlines()
    checks = [line for line in lines if line.startswith(("ok   ", "FAIL "))]
    if not lines or not lines[-1].endswith(" failed"):
        print(done.stdout[-1500:], done.stderr[-1500:])
        return None, len(checks)
    return [line[5:] for line in checks if line.startswith("FAIL ")], len(checks)


def main():
    parser = argparse.ArgumentParser()
    for name in ("plugin", "planted", "work", "toolchain", "cache"):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("--wrap", default="")
    options = parser.parse_args()
    good = True
    found, count = failed(options, options.plugin)
    good &= found == []
    print(f"the plug-in: {count} checks, failed: {found}", flush=True)
    # its last write comes right before the line, where without a wait the line is often too early
    found, count = failed(options, f"{options.planted} late")
    good &= found == []
    print(f"the plug-in that writes late: {count} checks, failed: {found}", flush=True)
    for fault, check in FAULTS.items():
        found, count = failed(options, f"{options.planted} {fault}")
        caught = found is not None and any(line.startswith(check) for line in found)
        good &= caught
        print(f"fault {fault}: {'found' if caught else 'NOT FOUND'}; {count} checks, failed: {found}", flush=True)
    # then no compile is complete, so the test stops at its first
    said = by_hand(options, f"{options.planted} runtime").stderr.strip()
    seen = "it ran with another Lean runtime" in said
    good &= seen
    print(f"another runtime than at the start: {'seen' if seen else 'NOT SEEN'}; {said[-200:]}", flush=True)
    return 0 if good else 1


if __name__ == "__main__":
    sys.exit(main())
