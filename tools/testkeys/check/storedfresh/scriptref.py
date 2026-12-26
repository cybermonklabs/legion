#!/usr/bin/env python3
"""The part of one script target's test log that belongs to one program, as test2json events.

A target of //packages/envoy/scripts runs several programs in one test: forced_order_linked_test
runs five (./internal/bus, ./consumernames, ./cmd/listener, ./cmd/dispatch,
./internal/dispatch/legion), in parallel, over eight shards. A reference counts only where each
name is tied to its own program, so this keeps the part of the log that the program named by
<import path> wrote, and nothing else.

Two shapes of log are read, and the shape is decided from the log itself:

  events  lines that are test2json events. packages/envoy/scripts/forced-order-run.sh pipes each
          test binary through `test2json -t -p <import path>`, so every event carries the import
          path of the package it belongs to in its Package field. The events of that package are
          printed, and no other.
  text    the output text, which is what forced-order-run.sh prints to its own standard output
          (`jq -j '.Output // empty'`), one block a test case, each block ended by the line
          `ok <import path>` or `FAIL <import path> (...)` that the script writes after it. The
          blocks of that package are passed through `go tool test2json -t -p <import path>`, which
          is the same conversion the events shape already carries.

A log that holds no part of this program prints nothing and exits 0: a shard that ran no test of
it is not a fault, and the union over the shards of the target is what the program's reference is.

Usage: scriptref.py <import path> <test.log>...
"""
import json
import re
import subprocess
import sys

TERMINATOR = re.compile(r"^(?:ok|FAIL)\s+(\S+)")


def events_of(lines, want):
    """The test2json events of `want`, where the log is already events."""
    out = []
    for line in lines:
        if not line.startswith("{"):
            continue
        try:
            event = json.loads(line)
        except ValueError:
            continue
        if isinstance(event, dict) and "Action" in event and event.get("Package") == want:
            out.append(line)
    return out


def text_of(lines, want):
    """The blocks of `want`, where the log is the output text of forced-order-run.sh."""
    kept, block = [], []
    for line in lines:
        block.append(line)
        match = TERMINATOR.match(line)
        if match:
            if match.group(1) == want:
                kept.extend(block)
            block = []
    return kept


def main():
    if len(sys.argv) < 3:
        sys.exit(__doc__)
    want = sys.argv[1]
    if not want:
        sys.exit("scriptref.py: no import path, so no name of this log can be tied to a program")
    lines = []
    for path in sys.argv[2:]:
        try:
            with open(path, errors="replace") as f:
                lines.extend(f.read().splitlines())
        except OSError as err:
            sys.exit("scriptref.py: cannot read %s: %s" % (path, err))
    if any(line.startswith("{") and '"Action"' in line for line in lines):
        for line in events_of(lines, want):
            print(line)
        return
    kept = text_of(lines, want)
    if not kept:
        return
    run = subprocess.run(["go", "tool", "test2json", "-t", "-p", want],
                         input="\n".join(kept) + "\n", capture_output=True, text=True)
    sys.stdout.write(run.stdout)
    if run.returncode != 0:
        sys.exit("scriptref.py: test2json exited %d: %s" % (run.returncode, run.stderr[:200]))


main()
