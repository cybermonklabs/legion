"""Read a control run's test.log of formal_model_dispatch_fence.

Usage: python3 control_read.py ts|b <test.log>

ts (TransactionStep lets a transaction one epoch below the fence commit): the unpatched replay's
row reads FAIL, and its Go output holds a replay_test.go state line that is the replay's own
disagreement (not 'model replay unavailable', which is a setup failure), and a --- FAIL of a trace.
b (setup failures planted in three Go fault builds alone): each planted fault's row reads NORESULT,
never 'caught', and its Go output holds the planted call's 'model replay unavailable: ...: context
canceled'; the unplanted fault go-raise-at-fence-waits stays caught and the unpatched replay passes.
Exit 0 when the control reads as it must (CAUGHT for ts; every plant NORESULT for b), 1 otherwise.
"""
import re
import sys

mode, path = sys.argv[1], sys.argv[2]
lines = open(path).read().splitlines()
ROW = re.compile(r"^(PASS|FAIL|NORESULT) dispatch-fence ")
rows = [(i, l) for i, l in enumerate(lines, 1) if ROW.match(l)]


def block(start):
    """The output lines after the row at test.log:start, up to the next result row."""
    out = []
    for i in range(start, len(lines)):
        if ROW.match(lines[i]):
            break
        out.append((i + 1, lines[i]))
    return out


def q(i, l):
    return f"test.log:{i}: {l.strip()[:400]}"


ok = True
if mode == "ts":
    row = [(i, l) for i, l in rows if l.startswith(("FAIL", "PASS", "NORESULT")) and " fenceCodeAgrees go-tests:" in l]
    if len(row) != 1:
        sys.exit(f"the unpatched replay's row is there {len(row)} times")
    i, l = row[0]
    print("row", q(i, l))
    states = [(j, m) for j, m in block(i) if re.search(r"replay_test\.go:\d+: state \d+ \(", m)]
    fails = [(j, m) for j, m in block(i) if m.startswith("--- FAIL: TestTheFenceCodeAgreesWithItsModel/")]
    setup = [(j, m) for j, m in states if "model replay unavailable" in m]
    disagree = [(j, m) for j, m in states if "model replay unavailable" not in m]
    for j, m in states + fails:
        print("   ", q(j, m))
    if not l.startswith("FAIL"):
        ok = False
        print("RESULT NOT caught: the replay's row does not read FAIL")
    elif setup or not disagree or not fails:
        ok = False
        print("RESULT could not run: the replay failed on setup or without a disagreement line")
    else:
        where = re.search(r"(replay_test\.go:\d+)", disagree[0][1]).group(1)
        print(f"RESULT CAUGHT: the replay reports a step where the code and the model disagree ({where}) and fails")
elif mode == "b":
    plants = {
        "go-no-epoch-comparison": r"\(takeGate\): model replay unavailable: read the fence of [^:]+: context canceled",
        "go-step-reads-before-gate": r"model replay unavailable: begin the write at epoch \d+: context canceled",
        "go-raise-reads-before-gate": r"\(init\): model replay unavailable: read the fence of [^:]+: context canceled",
    }
    for fault, want in plants.items():
        row = [(i, l) for i, l in rows if f" fault {fault} go-tests:" in l]
        if len(row) != 1:
            ok = False
            print(f"{fault}: its row is there {len(row)} times")
            continue
        i, l = row[0]
        print(f"{fault}: row", q(i, l))
        hit = [(j, m) for j, m in block(i) if re.search(want, m)]
        for j, m in hit[:1]:
            print("   ", q(j, m))
        if l.startswith("NORESULT") and "caught" not in l and hit:
            print(f"   {fault}: NORESULT on its planted setup failure, not caught")
        else:
            ok = False
            print(f"   {fault}: NOT as required (row {l.split(':')[0]!r}, planted failure line {'found' if hit else 'missing'})")
    other = [(i, l) for i, l in rows if " fault go-raise-at-fence-waits go-tests:" in l]
    base = [(i, l) for i, l in rows if " fenceCodeAgrees go-tests:" in l]
    for i, l in other + base:
        print("unplanted:", q(i, l))
    if not (other and other[0][1].startswith("PASS") and "caught" in other[0][1]):
        ok = False
        print("   go-raise-at-fence-waits is not caught: the plant reached a build it must not")
    if not (base and base[0][1].startswith("PASS")):
        ok = False
        print("   the unpatched replay does not pass: the plant reached the unpatched build")
    print("RESULT", "each planted setup failure reads NORESULT, never caught" if ok else "NOT as required")
else:
    sys.exit("mode: ts or b")
sys.exit(0 if ok else 1)
