# conflict-accepting.sh, conflict-retro.sh and conflict-reviewing.sh

- `conflict-accepting.sh`, `conflict-retro.sh` and `conflict-reviewing.sh`

  the review App approves head H, and the branch then takes M, a merge of `main` into H, while the issue stands in `accepting`, `retro` or `reviewing`, driven through the live daemon's GitHub envelopes, HTTP routes and worker stream;
  Dispatch's forward-merge read of H to M answers `base_merges_only`, the approval of H stands at M, and the daemon asks no review and asks nobody to merge the base;
  the required check runs again at M: in `reviewing` the round ends only once it passed there, and past the review the merger is told its settlement and merges M then

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/conflict-accepting.sh      # → "conflict accepting e2e: PASS in <n>s (evidence: <dir>)", exit 0
LEGION_TEST_PG_DSN=… bash scripts/e2e/conflict-retro.sh
LEGION_TEST_PG_DSN=… bash scripts/e2e/conflict-reviewing.sh
LEGION_TEST_PG_DSN=… bash scripts/e2e/conflict-accepting.sh --control approval-exact-head
LEGION_TEST_PG_DSN=… bash scripts/e2e/conflict-reviewing.sh --control <approval-exact-head|carry-ignores-checks>
```

`conflict-retro.sh` and `conflict-reviewing.sh` run `conflict-accepting.sh` with `--landing retro` and `--landing reviewing`; its own landing is `accepting`.
They use the same prerequisites, loopback database, private broker and external-service stand-ins as [`conflict-merger.sh`](./conflict-merger.md#conflict-mergersh), through `lib/live-daemon-proof.sh`.
Each runs one named test in `internal/daemon/conflict_after_review_live_test.go` with `-tags e2e`: `TestAForwardMergeInAcceptingAsksNoReviewLive`, `TestAForwardMergeInRetroAsksNoReviewLive` or `TestAForwardMergeInReviewingWaitsForItsChecksLive`.
The driver seeds an implementing issue, then drives the implementer's completion, the tester's pass, the reviewer's technical completion and the review App's approval of H through the daemon.
In `reviewing` GitHub answers H `blocked` while its required check runs, so the round waits on H; otherwise the check passed at H, GitHub answers H `clean`, and the approval moves the issue to `accepting`, and for `retro` the architect signs off.

Step 3 pushes M and GitHub's synchronize, with GitHub answering M `blocked` while its check runs, and the Dispatch stand-in holds the daemon's forward-merge read.
While the read is on its way the issue stays where it was and the reviewer and the architect are told nothing.
Once the read answers `base_merges_only` (the merge resolved a conflict, so `forward_merge_only` is false) the issue still stands where it was, the reviewer's role topic and live connection take nothing, the architect is told no stuck round, the daemon's rule says the approval of H stands at M (`classify.ApprovalStands` over the stored record), and no review request and no ask to merge the base is logged.
In `reviewing` step 4 reads the round waiting on M until CI settles the check passed at M and GitHub answers M `clean`, which moves the issue to `accepting`.
The last step signs off where the architect has not, completes retro at M and starts the merger, whose task names M.
Where M's check still runs, the merger's role topic takes nothing until CI settles it, and then takes that settlement.
GitHub's merge of M then moves the issue through `verifying` to `done`, and the reviewer has taken nothing since the approval.

Each control builds its driver from a scratch copy of the checkout with one rule of the daemon changed (`scripts/e2e/scratch-world/mutate.mjs`, through [`lib/controller-rig.sh`](./lib/controller-rig.md#libcontroller-rigsh)'s `controller_rig_control_driver`), and its run exits 0 only where the driver prints its line:

| control | landing | line |
| :--- | :--- | :--- |
| `approval-exact-head`: an approval stands at its own head alone | any | `FAIL step3-a-merge-of-main-lands-in-<landing> at approval-stands-at-the-merge` |
| `carry-ignores-checks`: a carried approval waits on no answer of GitHub's for its head | `reviewing` | `FAIL step3-a-merge-of-main-lands-in-reviewing at waits-for-the-merges-checks` |

In `reviewing` the first control fails on what the daemon does: the round is stuck, and the architect is told so.
Past the review no step of the daemon reads the carry of the issue's own pull request, so there it fails at the daemon's rule read over the stored record.
No step of the daemon reads M's checks past the review either, so `carry-ignores-checks` refuses any landing but `reviewing` (exit 2).

`CONFLICT_ACCEPTING_EVIDENCE_DIR`, `CONFLICT_RETRO_EVIDENCE_DIR` and `CONFLICT_REVIEWING_EVIDENCE_DIR` keep each landing's transcript, proof output, broker log and daemon log, and a control's `run.log` and `mutation.diff`; each defaults to a fresh temporary directory that the script prints.
`LEGION_E2E_NATS_BIN` can name an existing `nats-server`; otherwise the shared harness installs its pinned version.
