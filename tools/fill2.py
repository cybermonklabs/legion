"""fill.py <draft> <out> <head> <final run text>: the description of #20257."""
import sys

draft, out, head, final = sys.argv[1:5]
t = open(draft, encoding="utf-8").read()


def put(a, b):
    global t
    if t.count(a) != 1:
        sys.exit(f"{t.count(a)} times {a}")
    t = t.replace(a, b)


put("@@PROVEN@@", "the tests of the window and of the store on PostgreSQL with a stand-in for GitHub, and three controls that each take out one rule of this change (`## Verification`). Runs of a real older build beside this one, on one database, are the tester's. Their results stand in Dispatch.")
put("@@NOTPROVEN@@ ", "")
put("@@VERIFICATION@@", f"""- **The change on the merge train's code:** {final}
- **Two builds write one attempt:** `TestTwoBuildsWriteOneAttemptInTurn` stops one write at its first row and sends the other. It pairs each write of the older build with each of this one, in both orders. No pair ends as a deadlock, and both tables hold the same afterwards.
  - **Control, a function that locks nothing:** all pairs end as a deadlock, and the harness refuses the writes of 156 window tests (run `20270102T113108Z-d2200eff0603-05b9`).
  - **Control, a function that locks one row, with an idle limit of one second:** the six pairs with the deferral of a head's two attempts end as a deadlock, and after a stall the window posts a failure twice (run `20270102T113449Z-6a65ba3283fb-4402`). Three targets ran out of time there, which the control does not explain.
- **A receipt that arrives while the recovery waits:** `TestARecoveryKeepsTheReceiptThatItWaitedFor` sends it through a pass of the window.
  - **Control, a recovery that does not look again at the row after its wait:** the recovery overwrites the receipt's run in both tables (run `20270102T124822Z-0372f37f5137-bd3d`). Only this test and the next one fail in the whole `mergewindow` suite.
- **The App's id after a refused change:** `TestARefusedChangeOfARunOfTheReleaseBeforeStoresItsApp`. The same control leaves the App out of the write, and the run keeps App 0.
- **A process that stops:** `TestAStoppedWriteHoldsUpNoOtherAttempt` has three writes stand still and writes other attempts beside them. `TestAStallWhileTheWindowStoresAnAnswerPostsNothingTwice` stalls the window for 1.3 seconds between two statements.
- **Before the join:** the same suites passed at `c4de7292`, 67 of 67 targets (run `20270102T112114Z-c4de7292ce36-3234`), and `go_vet_darwin` too (run `20270102T112744Z-c4de7292ce36-4617`).
- **A write's wait behind a migration:** with production's row counts and a writer on each of the four tables, the longest wait was 270 to 309 ms in each of five runs. The tester measured it before the lock went. The statements that lock the tables have not changed since `4c1ec4f8`.""")
put("@@HEAD@@", head)
open(out, "w", encoding="utf-8").write(t)
print("places left:", t.count("@@"))
