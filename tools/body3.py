import sys
d, run, tests = sys.argv[1:4]
t = open(f"{d}/body.draft.md", encoding="utf-8").read()
def once(old, new):
    global t
    if t.count(old) != 1:
        sys.exit(f"{t.count(old)} matches: {old[:80]}")
    t = t.replace(old, new)
once("This is the first of three releases: it moves the values and deletes no table.", "This is the first of two releases: it moves the values and deletes no table, and a later one deletes the old pair.")
once("- **What ends this.** The header of `20270101063133_check_run_journal_mirror.up.sql` says which release ends the copies, the name and the lock.\n",
     "- **What ends this.** Once the rollback floor names this release, a later one compares the two pairs again and deletes the old pair, the copies, the name `mirrored:` and the lock in one step. No build from this release on names the old pair.\n")
once("@@HEAD@@", f"""- **At this head,** these targets passed on the cluster before the push, all {tests} of them (run `{run}`): `mergewindow_test`, `mergewindow_check_states_test`, `mergebotgithub_test`, `store_test`, `advisorystore_test` and `//packages/envoy:go_vet_linux`, each with every part. `ci` had not finished when this text was written.
  - The head merges `main` at `5b98d729`. One file was resolved by hand: in `mergewindow/evaluator_state.go`, the window takes the title that GitHub shows in the two new cases of #22093 as well, and still for its own check alone.
  - #22093 also brought `mergewindow/fact_wait_test.go`, which named the old pair in four statements. Git shows no conflict there. They name the new pair now.
  - The last commit changes only the header of `20270101063133_check_run_journal_mirror.up.sql`.
- **At `1414d7de`, which adds the limit of one second on the journal's lock:** 66 of 67 tests of the four larger suites passed (run `20270102T025122Z-1414d7debc14-50db`). `TestAMigrationCancelsTheGraphInItsWayAndNoOther` failed. It expected two index builds that run at once to finish in a fixed order, and it does not use these tables. #22035 corrected it on `main`, and the newest merge brings that in.
  - `TestAStoppedProcessHoldsUpAnotherInstallationForUnderThreeSeconds` is new and passed. It stops a process with two connections at the lock, for each build's writes, and gives the write of another installation three seconds.
  - On PostgreSQL 18.7, with the SQL of each build's write, that other write went through after 1.0 s behind one stopped connection, and after 2.0 to 2.1 s behind two. Without the limit it had not gone through after 14 s. The stopped writes were not stored.""")
once("@@STORE@@", "The four larger suites passed on the cluster too: `mergewindow_test`, `mergewindow_check_states_test` and `mergebotgithub_test` with 6 of 6 (run `20270102T014958Z-d19378dc82b0-30f6`), and `store_test` with 61 of 61 (run `20270102T021518Z-d19378dc82b0-2fb7`).")
if "@@" in t:
    sys.exit("a placeholder is left")
open(f"{d}/body.final.md", "w", encoding="utf-8").write(t)
print(len(t))
