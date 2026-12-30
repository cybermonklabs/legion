# Closing an issue reads its checks

From the checkout root, run:

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  CHECK_STATES_E2E_CASES=done-reads-checks bash scripts/e2e/check-states.sh
```

Use the prerequisites in [`check-states.sh`](../../check-states.sh):
loopback PostgreSQL with `pgvector` and a role that can create databases, and the local build and runtime tools.
This group also needs `bun` on `PATH` and the checkout's dependencies (`bun install` at the root).
It does not start a tester pane.
The runner builds or takes the driver (`CHECK_STATES_DRIVER`), Dispatch (`CHECK_STATES_DISPATCH_BIN`), and listener (`CHECK_STATES_LISTENER_BIN`).
Use the same driver and listener for the base, the fixed server, and each faulted server; set `CHECK_STATES_DISPATCH_BIN` to the Dispatch binary under test.
Use a fresh `CHECK_STATES_EVIDENCE_DIR` per run.

The group files issues without a Legion run.
In a run of this group alone, the parent is `ACME-1`, its eligible child is `ACME-2`, and the merged issue is `ACME-3`.
The GitHub stand-in holds pull requests in the shared fixture repository `acme/widgets`.
The driver posts `pull_request` deliveries to the real listener and waits for Dispatch to store their heads;
it does not write the pull request or result tables.
It records results and asks for the status change with the real `dispatch` command.
The refusal probe captures the real server's HTTP envelope without changing it.
P is the issue's assignee, S presents P's personal token as its own session, and the third caller presents a different person's token as a different session.

- `failing-check`: After #72 merges, `k2` fails at its final head and eleven other checks have no result.
  Each caller gets `409 ISSUE_CHECKS_NOT_PASSING` naming `k2` and the next nine checks, `and 2 more`, `dispatch results --issue ACME-3`, and the remedy.
  The issue stays open.

- `all-pass`: The remaining checks, `k2` and `k6`, pass at #72's final head.
  The close is taken.

- `no-merge`: A separate issue has a failing check at open #75 and no merged pull request.
  The close is taken.

- `edited`: Restore a failure of `k2` and leave `k6` passing.
  The close is refused before P deletes `k2` through `dispatch doc-edit` and is taken after that edit.

- `after-merge`: An `after_merge` check `k9` has no result at the merge of #72.
  The close is refused and names `k9`; with a pass at the merge commit it is taken.

- `open-pr`: Open #74 on a branch no check names.
  The refusal names branchless `k1` without a result at #74, not `k6`, whose named branch still compares at #72's final head.
  Once `k1` passes at #74, the close is taken.

- `no-state`: A manual check without a result gets `409 ISSUE_CHECKS_NOT_PASSING`.
  A job-named check alone gets `503 ISSUE_CHECKS_UNREADABLE` while Dispatch's CI record holds no row of #72's final head (`no-state-record`, before and after the close): no delivery of the group brings that head's CI.
  The 503 names the check and `read_failed`, the results command and remedy, and asks the caller to retry.
  Together with a manual check that reads no for a fail, the same unreadable check gets `409 ISSUE_CHECKS_NOT_PASSING` naming both.
  All three leave the issue open, and no close asks GitHub anything (`no-state-github-log`): the close reads the record.

- `include-children`: The close would visit the eligible grandchild first, then the eligible lower-numbered sibling, then `ACME-3` with its failing `k2`, and finally `ACME-1`.
  Both dry and real requests get `409 ISSUE_CHECKS_NOT_PASSING` naming `ACME-3` and `k2`, with `changed: []`.
  All four issues stay open and their last event sequences stay unchanged.

## Controls

Run the unchanged group first against a server that checks each close but does not check the whole group before writing.
`include-children-real` must see a refusal that lists the grandchild and sibling in `changed`, because that server closes them before it reaches `ACME-3`.
Then run it against the fixed server.
Apply each of the following changes to production code alone in a separate scratch build.
Reuse the unchanged driver and fixtures.
The listed assertion must fail; a setup failure or a failure only in another row is not evidence.

- `failing-check` / `failing-check-refusal`: In `ReadProjectedCloseChecks`, set `read.Refusal` to nil right after `closeChecksRefusal` assigns it.
  P's close returns 503 `ISSUE_CHECKS_CHANGED`, not 409, because the stored decision does not confirm a close whose checks do not all answer yes.

- `no-merge` / `no-merge-accepted`: In `hasMergedCloseHead`, return `len(heads) > 0`, treating an open head as merged.
  Keep #75 open and its failing result unchanged.
  The close is wrongly refused instead of returning 200.

- `all-pass` / `all-pass-accepted`: Return the 409 `ISSUE_CHECKS_NOT_PASSING` error instead of success when the computed list of non-passing checks is empty, but keep the no-merge return.
  A close with all passes is refused.

- `after-merge` / `after-merge-refusal`: In `closeChecksRefusal`, skip checks whose `When` is not `before_merge` when selecting non-passing checks.
  The close with `k9` missing returns 503 `ISSUE_CHECKS_CHANGED`, not 409, because the stored decision refuses to confirm a missing check.

- `open-pr` / `open-pr-refusal`: When an open pull request exists, pass its commit as `at` to `discoverIssueChecks` from `ReadProjectedCloseChecks` instead of `NoCommitNamed`.
  With no open pull request, keep the normal comparison.
  The close returns 503 `ISSUE_CHECKS_CHANGED`, not 409, because the stored decision compares every head and does not confirm the refusal.

- `no-state` / `no-state-unreadable-refusal`: In `closeChecksRefusal` alone, count a job-named check whose effective reason is `read_failed` as passing.
  Leave the public results read unchanged.
  The unreadable-only close returns 503 `ISSUE_CHECKS_CHANGED`, not `ISSUE_CHECKS_UNREADABLE`, because the stored decision refuses to confirm the failed read as a pass.

- `no-state` / `no-state-unreadable-refusal`:
  Return the ordinary 409 `ISSUE_CHECKS_NOT_PASSING` instead of the 503 for the case where all non-passing checks failed their reads.
  The unreadable-only close returns 409, not 503.

- `no-state` / `no-state-mixed-refusal`: Select the 503 whenever any non-passing check failed its read, rather than only when all did.
  The close with both a failed read and a failing result returns 503, not 409.

- `no-state` / `no-state-unreadable-refusal`:
  Remove `dispatch results --issue <KEY>` from the 503 message, leaving its status, code, check summary and retry instruction alone.
  The real 503 and the command's output lack the required results command.
