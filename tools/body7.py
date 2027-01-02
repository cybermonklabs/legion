"""body7.py <body.m6.md> <out> key=value...: the text of #20257 for the head with the repair of the lock and the App id change."""
import re, sys
src, out = sys.argv[1:3]
v = dict(a.split("=", 1) for a in sys.argv[3:])
t = open(src).read()


def rep(a, b):
    global t
    if t.count(a) != 1:
        sys.exit(f"{t.count(a)} times: {a[:90]}")
    t = t.replace(a, b)


rep(t[t.index("- **A run with no App:**"):t.index("- **Old rows:**")],
    "- **A run with no App:** an older build stores no App id. A row without one counts as a run of the App that the server signs as. The next post stores the id, and so does a pass in which GitHub shows the row's own run. The window takes the id from the snapshot of the pull requests, so it has it also where the configuration has the App's client id alone.\n")
rep("A later pass does the ended write again.\n",
    "A later pass does the ended write again.\n"
    "- **A receipt that waits:** the receipt of a posted run can hold that lock while it waits up to five seconds for a row that its own stalled confirmation holds. Another write then goes on without the lock two seconds after its own transaction began, in both builds. The receipt keeps its wait and is stored. No write passes a holder of the lock that is only slow.\n")
a = t.index("**Not proven:**"); b = t.index("At `3c0e46c0`, which has the code of #15158", a)
t = t[:a] + "**Not proven:** " + v["TWOBUILDS"] + " A process that stops with two connections at the lock, followed at once by a receipt that waits for its row, can hold a write up for more than three seconds. " + t[b:]
rep("- **A recovery keeps the lock and the limit,**",
    "- **A write that goes on without the lock** needs a holder that itself waits for a lock. In the real builds that is the receipt of an attempt whose confirmation is still open. That confirmation runs on the session that holds the lease `merge-window`, so no other process can recover or observe an attempt of the window then, and no other write wants that row. The two seconds count from the start of the transaction, because a reservation has two or three statements and waits for the one before it at its installation's budget. A holder that is only slow could be a recovery of the same attempt. Passing it could end in a deadlock, and a recovery that ends so lets the window post a failure twice.\n"
    "- **A recovery keeps the lock and the limit,**")
rep("    - `TestTheWindowKeepsTheRun" if "    - `TestTheWindowKeepsTheRun" in t else "  - `TestTheWindowKeepsTheRunThatTheReleaseBeforePosted` and `TestARunKeepsItsAppWhereTheWriterCannotNameOne` cover",
    "  - `TestTheWindowKeepsTheRunThatTheReleaseBeforePosted` and `TestARunKeepsItsAppWhereTheWriterCannotNameOne` covered")
rep("- **At this head, `4c1ec4f8`:**",
    f"""- **At this head, `{v['HEAD'][:8]}`:** {v['RUN']}
  - `TestNoWriteWaitsThreeSecondsBehindAReceiptThatWaitsForItsRow` has a confirmation hold the row and a receipt wait for it. Two reservations of one installation then finish within three seconds of their start, with each build's SQL, and the receipt is stored once the row is free.
  - `TestNoWritePassesAHolderThatIsOnlySlow` has a recovery stand still for 2.5 seconds between its two rows. The other build's receipt of the same attempt waits for it, and both are stored.
  - **Control:** `{v['CONTROL'][:8]}` runs both tests with three other forms of the lock (run `{v['CRUN']}`). {v['CRESULT']}
  - `TestARunHasTheAppThatTheSnapshotNames` and `TestAConfirmedRunOfTheReleaseBeforeGetsItsApp` cover the App's id. Both find App 0 where 1 is right on the code of `4c1ec4f8` (run `20270102T073233Z-eef58cb53b55-4769`). `TestARunFoundAfterALostAnswerHasItsApp` keeps a case that an older test had.
- **At `4c1ec4f8`, before the last two commits:** `ci` passed, and""")
t = re.sub(r"head `[0-9a-f]{40}`\s*$", f"head `{v['HEAD']}`\n", t)
open(out, "w").write(t)
