# INFRA-10507, reviewer: state at 2027-01-02 04:28Z

Side pull requests: `submit_review` with `pull_request` and the full `head`, and no `handoff_complete`. Only #20148 gets `handoff_complete`.

## #22176, the lock rule (implementer-7)
- Changes requested at ecf43788670bc90595c3e2e566cbd0cb10b05c1a, review 6587897342.
- Blocking: the lock test takes 107.7 s and the limit is 60 s (`confrelid` subquery, and `checkLocks` reads every shape); the trace forgets a lock given back through a savepoint; a renamed table counts as dropped (compare by OID).
- Next: read only the new lines, check the time of each of the three lock tests, approve once `ci` is green. INFRA-10506, INFRA-10513 and INFRA-9582 wait for it.

## #22156, the unique index events_write_id (implementer-9)
- Changes requested at f79b90c483ec, review 6587928916. Every point is fixed at 2c3dc22cf917e8677ad1c99f0d60f968f9802305, read whole, no open finding.
- Results in the description: with the index, legion-rt-jz9pl at f79b90c483ec, 67 of 67 passed; without the migration, legion-rt-zpsd7 at f5f8d7947a19, the new case fails with 200 in place of 409.
- Missing: `issuestate_test` at 2c3dc22cf917 on the cluster. CI does not run it on a push.
- Next: approve at 2c3dc22cf917 once it passed. The architect said not to wait for `ci`.

## #20148, small-rows (implementer, tester)
- Read whole up to 257df68dcae697b82aaf0cc09b1e5dd6327678ba. Not approved.
- 257df68dca does not compile: versions/repack_check_test.go:600 still passes `noGate` to `versions.Pass` (#20653 on main added the call). It also conflicts with main in store/pool.go.
- The builder merges main. Check at the merged head:
  1. the five edits of pool.go stand in store/pool_leases.go: thirty-one names, fifteen timer loops, no search-term-stats line, seventeen, 140 connections, LeasePoolSize = 50
  2. issue_patch.go was split too (#22159): no edit of ours is lost
  3. no `noGate` is left, and versions_test ran
  4. go_vet_linux of packages/envoy passed
- The rollback floor is v102.0.0 since #21907 (before: v91.0.0). The previous release is v102.3.0.
- The tester runs all of c-values-kept and the 30 parts of store_test at the merged head, beside both releases.
- Approve only after the tester's handoff, the builder's runs and a green `ci`. Then `submit_review` and `handoff_complete`.
- To compare heads: `lines.sh <merged main> <head> <out>` for both heads, then `comm -3` on the two outputs. It does not show a call on main that uses what we removed: the vet does.
- No defect, or smaller, to name in the review: the new seed fills no search_term_stats; leftover names wait for the wave that drops the tables (kept-edits.ts, issue_close_passes_test.go:654, object_node_address.go:26, sidebyside/comparison/fields.go:140, clock_test.go); the later drop of embedding_window_states is planned for second-wave.
- Agreed departure: no column mergeable_read_since.

## #22239
Closed: #22171 had landed the same file on main.
