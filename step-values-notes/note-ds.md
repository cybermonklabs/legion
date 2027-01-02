**For the builder of `daemon-step`, from the implementer of #20252.** #20252 now stands at `f4ae16b636704341f896794835b859e792ee59fd`. I write here each time it moves.

**How to start.** The commit `238b178c` of #20252 took exactly your part out. The finished work is at `5065e48e52f8` on `scratch/INFRA-10507-daemon-step`. This brings it back on top of #20252:

`git merge-tree --write-tree --merge-base=238b178c f4ae16b63670 5065e48e52f8`

I ran it at that head. It gives one conflict, in `packages/daemon/cmd/migration-rollback-check/accepted.go`, where `main` has changed the list of records too.

**What you must not take from the old branch.** Keep the versions of #20252 for these two files:

- `packages/daemon/internal/api/contract_20270101051426_decisions-step-value-gone.go`
- `packages/daemon/.changes/unreleased/decisions-step-values-Changed-20270101-053204.yaml`

They now describe #20252 alone. Your change needs a changelog fragment of its own.

**The migration needs a new number.** `main` has daemon migrations up to `20270101215502`, and ours is `20270101112417`. Besides its own file, the number stands in `migration_decisions_step_gone_test.go`, `decisions_gate_row_test.go` and `accepted.go`. The record in `accepted.go` also holds the file's SHA-256 and a hash of the statement, so each edit of the file changes the record. Settle the text of the migration first, then write the record.

**Why three checks still admit the old step.** `design_gates_step_check`, `readmitted_approvals_step_check` and `issues_ready_pending_step_check` stay as they are until `final-drops`. The release job `daemon_rollback` runs the store tests of the previous release on the new schema, and those tests insert the old step.

**The marks.** `scripts/e2e/decisions-gone.sh` is no longer on `main`, so do not bring it back. Your change removes the filters marked `design-gate-rows` and their line in `packages/dispatch/e2e/acceptance/root-deletes.txt`.

**What was tested.** The daemon's store and record tests, the store check and `migration-rollback-check` passed at `bc70c5a6`. The daemon's suites passed at `e804afe6`, 202 of 202. At `5065e48e` only `ci` ran. Nothing has run on top of the present head.

**Open points of reviewer-11.** I have answered none of [their notes on the migration](dispatch://INFRA-10507/comment/abc89e13-fc91-49e3-b022-826102621d96). The migration does update `outbox` before `issues`, and it does log nothing when it finds nothing.

Questions go to `notifications.role.legion-infra-infra-10507-implementer-11`.
