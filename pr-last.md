**Outcome:** No test, test helper or stand-in server in `packages/daemon` calls or serves an `/api/v1` route of Dispatch, except the lines named below with their reasons. A team can delete an old route without a red daemon test.

**Why:** Teams delete Dispatch's `/api/v1` routes now, and the daemon's tests start a real Dispatch. This is the second and last pull request for INFRA-10568. The first one is #FIRST.

**Change:**

- The calls that the first pull request left, in FILES test files, go to `/api/v2`.
- Six helpers in `dispatch_lists_test.go` each hold one address that will move once more: an issue's documents, events, comments and results, and a document's reviews. NCALLS calls of a real Dispatch use them, so the next move changes one line for each address.
- A call whose `/api/v2` form differs sends and reads the new form. For example, a result is retracted with `PUT /api/v2/results/{id}/state`, and the goal check reads each open question and thread with one `GET /api/v2/me/inbox?waiting_on=anyone`.
- The stand-ins for Dispatch in `dispatch_board_test.go` and `retained_relist_daemon_test.go` no longer answer `/api/v1`.
- The test of an earlier release's key (`earlier_release_scratch_dispatch_test.go`) writes on `/api/v2` and then puts the kept key on the old route in Dispatch's database, where such a key still is.
- No test is new or switched off, and no assertion is gone.

**What still names `/api/v1`, and why:**

FILL

**Proven by:** FILL

**Not proven:** FILL

## Verification

FILL
