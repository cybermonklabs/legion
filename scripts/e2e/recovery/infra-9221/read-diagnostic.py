from pathlib import Path
import re
import sys
import tarfile


STAGES = (
    "resume API",
    "await architect launch",
    "mark architect ready",
    "read resumed session",
    "register original recipient",
    "make held row due",
    "await held row removal",
    "await supervisor settlement",
)
TRACE = re.compile(r"A25 trace (\S+) (begin|end) ([^\n]+)")
HELD = re.compile(r"A25 (\S+) after-restart claim=.* durable=1 tree starts=0 direct=0 relays=0")


def events_of(case):
    held = HELD.findall(case)
    if len(held) != 1:
        raise ValueError(f"expected one paused-restart record; read {len(held)}")
    issue, = held
    events = TRACE.findall(case)
    expected = [(issue, edge, stage) for stage in STAGES for edge in ("begin", "end")]
    if not events:
        raise ValueError(f"{issue}: no trace after paused restart")
    if events != expected[:len(events)]:
        raise ValueError(f"{issue}: trace skipped, duplicated or reordered a stage")
    if case.index("after-restart claim=") > case.index("A25 trace "):
        raise ValueError(f"{issue}: trace precedes paused-restart proof")
    return issue, events


def observe(case):
    issue, events = events_of(case)
    if len(events) == 2 * len(STAGES):
        return issue, "all traced calls returned"
    _, edge, stage = events[-1]
    if edge == "end":
        return issue, f"unknown after {stage} returned"
    if "signal: killed" not in case and "test timed out" not in case and "timed out after" not in case and " gave up " not in case:
        return issue, f"{stage} entered without a terminal wait result"
    return issue, f"{stage} entered and did not return before timeout"


p = Path(sys.argv[1])
with tarfile.open(p) as a:
    f = a.extractfile("receipt-evidence/positive.log")
    if f is None:
        raise SystemExit("UNKNOWN: archive has no regular positive.log")
    log = f.read().decode()
parts = re.split(r"^=== RUN   TestStoppedArchitectAtTheBroker/(files|postgres)\n", log, flags=re.M)
if len(parts) != 5 or parts[1::2] != ["files", "postgres"]:
    raise SystemExit("UNKNOWN: the archive did not enumerate one Files and one PostgreSQL subtest")
for backend, case in zip(parts[1::2], parts[2::2]):
    issue, events = events_of(case)
    first = f"A25 trace {issue} begin {STAGES[0]}"
    mutants = (case.replace(first, "missing resume trace", 1), case.replace(first, first + "\n" + first, 1), case.replace(first, first.replace("begin", "end", 1), 1))
    for mutant in mutants:
        try:
            events_of(mutant)
        except ValueError as error:
            print(backend, "rejected control:", error)
        else:
            raise SystemExit(f"{backend}: accepted an altered trace")
    print(backend, *observe(case), f"({len(events)} stage markers)")
