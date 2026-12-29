# issue-branch-after-merge.sh

Tools: `bash`, `go`, `bun`, `git`, `jj`, `awk`, `python3`, `tee`.
Cases: `next-change-branch-at-base`.

Run `bash scripts/e2e/issue-branch-after-merge.sh` from the checkout with the repository's Bun dependencies installed.
Set `LEGION_TEST_PG_DSN` to an isolated loopback PostgreSQL server, or use the script step's `DATABASE_URL`.
The script starts its own Dispatch server, NATS JetStream, daemon and controlled worker processes.
It selects only `^TestIssueBranchAfterMergeLive$` in `packages/daemon/internal/daemon` with the `e2e,testhooks` build tags.

The original implementation reports a pull request which the fixture squash-merges into `main`.
Dispatch records the protected merge against the original issue and credits that attempt with delivery.
A second pull request on the same issue advances `main`.
A failed review of the first implementation records a defect on the delivered attempt, and the architect selects an added implementation task that names that defect.
The next worker's prompt must link the first pull request.
The fixture resolves the link through the GitHub stand-in and checks the number, final head, squash commit and base against the observed merge.

Each checkout runs against a separate bare copy of the observed repository and restricts Git transport to files.
The `prior-head` subtest first passes the squash commit to `legion working-copy --merged-head` and checks that both the branch and working-copy parent stay at the final reviewed head.
The `deleted-branch` subtest confirms the branch is present, deletes it and verifies that the same `git ls-remote --exit-code` query returns status 2 with no match immediately before checkout.
Its GitHub CLI stand-in handles only ref creation and writes the requested commit to the local origin.
Both subtests pass the final reviewed head from the resolved link and require the command to print the issue working-copy directory.
Both the branch on origin and the working-copy parent must reach the independently advanced `main`.

Set `ISSUE_BRANCH_AFTER_MERGE_EVIDENCE_DIR` to keep the evidence in a chosen directory.
Otherwise the script writes it beneath `TMPDIR` and prints that directory.
The evidence holds the protected finalization, authorized launch, received prompt, resolved pull request, checkout results and `proof.log`.
