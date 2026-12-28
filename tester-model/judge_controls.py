"""Judge one replay control of the dispatch-fence model from its test.log.

Usage: python3 judge_controls.py ts|ts-replay|unclassified|drop <test.log>
A missing log, a log with no Go test run, a build error, a panic or a timeout is COULD NOT RUN: it
is never a catch. A catch is the named assertion's own line. Exit 0 caught, 10 caught by the
preflight alone (the model's replay did not run), 1 not caught, 2 could not run.

ts            TransactionStep lets a write one epoch below the fence commit, in the whole target.
ts-replay     the same change, with the declared replay alone in the target.
unclassified  the replay no longer calls a raise's failed setup at the gate unavailable.
drop          the target's faults object leaves go-raise-at-fence-waits out.
"""
import os
import re
import sys

mode, path = sys.argv[1:3]


def end(code, text):
    print("RESULT", text)
    sys.exit(code)


if not os.path.isfile(path) or os.path.getsize(path) == 0:
    end(2, f"COULD NOT RUN: no test.log at {path}")
lines = [line.lstrip("\x16") for line in open(path, errors="replace").read().splitlines()]
ROW = re.compile(r"^(PASS|FAIL|NORESULT|NOTRUN|DEFERRED) dispatch-fence[ :]")
first = next((i for i, line in enumerate(lines) if ROW.match(line)), len(lines))
prelude = list(enumerate(lines[:first], 1))
rows = [(i, line) for i, line in enumerate(lines, 1) if ROW.match(line)]


def quote(hits, limit=4):
    for i, line in hits[:limit]:
        print(f"   test.log:{i}: {line.strip()[:500]}")


def after(row):
    """The output between a result row and the next one."""
    stop = next((i for i, _ in rows if i > row), len(lines) + 1)
    return [(i, lines[i - 1]) for i in range(row + 1, stop)]


def disagreements(block):
    """The replay's own step reports: a state line that names no unavailable replay."""
    return [(i, line) for i, line in block
            if re.search(r"replay_test\.go:\d+: state \d+ \(\w+\): ", line) and "model replay unavailable" not in line]


for i, line in enumerate(lines, 1):
    if re.search(r"^\s*(panic:|fatal error:)|-- Test timed out|\*\*\* Test killed", line):
        quote([(i, line)])
        end(2, "COULD NOT RUN: a panic, a fatal error or a timeout")

BELOW = r"epoch 1\b.*committed after raises to 2 had returned|the code's step passed it"
BASE = re.compile(r"^\w+ dispatch-fence fenceCodeAgrees go-tests: ")
if mode == "ts":
    base = [(i, line) for i, line in rows if BASE.match(line)]
    if base:
        i, line = base[0]
        quote([(i, line)])
        hits = disagreements(after(i))
        quote(hits)
        if line.startswith("FAIL ") and hits:
            end(0, "CAUGHT by the model's replay: it reports a step where the code and the model disagree, and fails")
        end(1 if line.startswith("PASS ") else 2, "NOT caught by the model's replay")
    failed = [(i, line) for i, line in prelude if re.match(r"\s*--- FAIL: TestReplayRaiseControl \(", line)]
    hits = disagreements(prelude)
    quote(failed + hits)
    if failed and hits:
        end(10, "caught by the preflight's TestReplayRaiseControl before any model row: the model's replay did not run")
    end(2, "COULD NOT RUN: no model row, and no disagreement of TestReplayRaiseControl")
elif mode == "ts-replay":
    failed = [(i, line) for i, line in enumerate(lines, 1) if re.match(r"\s*--- FAIL: TestTheFenceCodeAgreesWithItsModel(/| \()", line)]
    hits = [(i, line) for i, line in disagreements(list(enumerate(lines, 1))) if re.search(BELOW, line)]
    quote(hits + failed)
    if len(failed) >= 2 and hits:
        end(0, "CAUGHT: TestTheFenceCodeAgreesWithItsModel reports the step where the code and the model disagree, and fails")
    if any(re.match(r"--- PASS: TestTheFenceCodeAgreesWithItsModel \(", line) for line in lines):
        end(1, "NOT caught: the declared replay passes")
    end(2, "COULD NOT RUN: the declared replay did not end on a disagreement of a stale epoch's commit")
elif mode == "unclassified":
    failed = [(i, line) for i, line in prelude if re.match(r"\s*--- FAIL: TestReplayRaiseSetupFailures/gateRaise/begin \(", line)]
    said = [(i, line) for i, line in prelude if "a raise setup failure answered" in line and "want an unavailable replay" in line]
    others = [(i, line) for i, line in prelude if re.match(r"\s*--- FAIL: TestReplayRaiseSetupFailures/", line) and "gateRaise/begin" not in line]
    quote(said + failed + others)
    if rows:
        quote(rows)
        end(1, "NOT caught before the pipeline: the target went on to model rows")
    if failed and said and not others:
        end(0, "CAUGHT: the preflight's gateRaise/begin case fails on the lost classification, before any model row")
    end(2, "COULD NOT RUN: no failure of the preflight's gateRaise/begin case on its own assertion")
elif mode == "drop":
    if not rows:
        end(2, "COULD NOT RUN: no model row")
    base = [(i, line) for i, line in rows if BASE.match(line)]
    faults = [(i, line) for i, line in rows if " fenceCodeAgrees fault " in line]
    quote(base + faults, 6)
    if base and base[0][1].startswith("NORESULT ") and 'leaves out the fault "go-raise-at-fence-waits"' in base[0][1] \
            and faults and not any("caught" in line for _, line in faults):
        end(0, "CAUGHT: the runner refuses the faults object, and no Go fault reads caught")
    end(1, "NOT caught")
else:
    sys.exit(__doc__)
