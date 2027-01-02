"""body6.py <folder> <head> <result of the head's run> <result of the control>: the pull request's text for the repair."""
import sys

d, head, result, control = sys.argv[1:5]
t = open(d + "/body.m5.md", encoding="utf-8").read()


def swap(start, end, new):
    global t
    if t.count(start) != 1:
        sys.exit(f"{t.count(start)} times: {start[:80]!r}")
    a = t.index(start)
    b = t.index(end, a + len(start)) if end else len(t)
    t = t[:a] + new + t[b:]


swap("- **A run with no App:**", "- **Old rows:**",
     "- **A run with no App:** an older build stores no App id. A row without one counts as a run of the App that the server signs as, and the next post stores the id. Where the configuration has the App's client id alone, the window reads the id from GitHub once. A write without an id keeps the one that the run already has. Until GitHub has named the App, a new run is stored without one, and the first write after that stores it.\n")
swap("- **A stopped process:**", "\n\n**Proven by:**",
     "- **A stopped process:** until a later release deletes the old pair, one lock orders the writes of attempts for every installation. PostgreSQL ends a transaction that took this lock and then sends nothing for a second, in the older build too. A later pass does the ended write again.\n"
     "- **GitHub's answer:** the transaction that stores a run or a refusal takes no such lock, in both builds. So a process that stalls there for 1 to 15 seconds still stores the answer, and the same verdict is not posted again.")
swap("**Not proven:** no run with two builds has this head.", " At `3c0e46c0`, which has the code of #15158,",
     "**Not proven:** no run with two builds had this head when this text was written. The tester's runs beside `legion-envoy-v91.0.0` and `legion-envoy-v102.7.1` passed at `c6726dfa`. The lock of the journal has changed since then, so they do not stand for this head. The result goes to `c-values-kept`.")
swap(" The third takes this change into the five files that #22338 made of `evaluator.go`.", "\n\n## How two builds write",
     " The third takes this change into the five files that #22338 made of `evaluator.go`. The fourth puts the declaration of `check-run-journal` into the files that #21534 made for it. The last commit repairs the two findings of the review at `ed48b3d2`: the lock of the journal, and the App's id.")
swap("- **One lock before the first row.**", "- **Nothing comes after that lock.**",
     "- **One lock before a write of an attempt.** A direct write of an attempt, in either table, takes the advisory lock `check-run-journal` in a statement trigger, before it locks a row. The older build writes the old pair first and the new build writes the new pair first, so without the lock they could wait for each other. The lock comes after the lock of an installation's budget, never before it. `TestAReservationTakesTheBudgetsLockBeforeTheJournals` holds that order.\n"
     "- **No lock for the answer.** A write of a verdict takes none, and neither does an update that changes only an attempt's `unresolved`. The transaction that stores GitHub's answer consists of these two. It can do without: each build writes the window's verdicts only on the session that holds the lease `merge-window`, and until it commits, its attempt is unresolved for everyone else, while the cleanup deletes only resolved ones. The tester read this in the source of `v102.0.0` and `v102.3.0`.\n"
     "- **A recovery that is ended posts nothing twice.** It begins with the attempt, so it keeps the lock and the limit. The limit ends the session that holds the lease, so each later write of that pass fails. The next pass finds the same state and recovers.\n")
swap("A load test wrote with the statements of both builds at once, on PostgreSQL 18, and then summed each journal. The first row is the change.", " Each other row",
     "**The rule for the lock, measured** on PostgreSQL 18.7, with the SQL of both builds, ten connections, 25 seconds each, and the window's writes under a lease. The two pairs held the same rows after each run:\n\n"
     "|Rule|Transactions|Deadlocks|\n|---|---|---|\n|The change: a lock for each write of an attempt, except one of `unresolved` alone|7,740|0|\n|No lock for a session that holds the lease|2,340|9|\n|No lock|3,666|23|\n\n"
     "An earlier load test wrote with the statements of both builds at once, without a lease, and then summed each journal. Its first row is the change as it was until `ed48b3d2`, when writes of verdicts took the lock too.")
swap("- **At this head, the merge of `main` at `f4b71830`, no test had run when this text was written.**", "  - #22338 split",
     f"- **At this head, `{head[:8]}`:** {result}\n"
     "  - `TestTheAnswerToAPostWaitsForNoLockAndOutlastsAStall` stores a run and a refusal with each build's SQL. It stalls for 1.3 seconds between the two statements, while another transaction holds the lock.\n"
     "  - `TestAStallWhileTheWindowStoresAnAnswerPostsNothingTwice` stalls the window itself: in a confirmation while an earlier success is held, in a refusal and in a recovery.\n"
     f"  - **Control:** {control}\n"
     "  - `TestTheWindowKeepsTheRunThatTheReleaseBeforePosted` and `TestARunKeepsItsAppWhereTheWriterCannotNameOne` cover the App's id where the configuration has the client id alone: after a copied row, after a recovery, and where GitHub does not answer.\n"
     "  - The merge of `main` at `7d673cb7` leaves the 1,434 lines that this change adds and removes as they were at `ed48b3d2`. The lock's declaration stands in `families.go` and `statements.go` now, where #21534 moved the others.\n"
     "- **At `ed48b3d2`, the merge of `main` at `f4b71830`:** `ci` failed, because `main` then had two migrations with the number `20270102020000`. #22486 repaired that. The larger suites did not run at that commit.\n")
swap("Checks: `dispatch results --issue INFRA-10507`, head `", None, f"Checks: `dispatch results --issue INFRA-10507`, head `{head}`\n")
swap("- **At `c6726dfa`, the commit before this head:**", " `ci` passed. These", "- **At `c6726dfa`, the commit before `ed48b3d2`:**")
open(d + "/body.m6.md", "w", encoding="utf-8").write(t)
