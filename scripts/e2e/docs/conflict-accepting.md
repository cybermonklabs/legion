# conflict-accepting.sh, conflict-retro.sh and conflict-reviewing.sh

- `conflict-accepting.sh`, `conflict-retro.sh` and `conflict-reviewing.sh`

  the review App approves head H, and the branch then takes M, a merge of main, while the issue stands in `accepting`, `retro` or `reviewing`, driven through the live daemon's GitHub envelopes, HTTP routes and worker stream;
  GitHub's stand-in answers M's parents, the daemon judges the move a forward merge of main, and it asks no review and asks nobody to merge the base;
  in `accepting` and `retro`, a linked pull request also takes a merge of main, and the merger's task says its approval stands at that pull request's new head;
  the required check runs again at M: in `reviewing` the round ends only once it passed there, and past the review the merger is told its settlement and merges M then.
  The accepting driver also runs a separate confirmed-conflict case with a real Git repository, described below.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/conflict-accepting.sh      # → "conflict accepting e2e: PASS in <n>s (evidence: <dir>)", exit 0
LEGION_TEST_PG_DSN=… bash scripts/e2e/conflict-retro.sh
LEGION_TEST_PG_DSN=… bash scripts/e2e/conflict-reviewing.sh
LEGION_TEST_PG_DSN=… bash scripts/e2e/conflict-accepting.sh --control <approval-exact-head|linked-approval-exact-head|told-each-tick>
LEGION_TEST_PG_DSN=… bash scripts/e2e/conflict-retro.sh --control <approval-exact-head|linked-approval-exact-head|told-each-tick>
LEGION_TEST_PG_DSN=… bash scripts/e2e/conflict-reviewing.sh --control <approval-exact-head|carry-ignores-checks|told-each-tick>
LEGION_TEST_PG_DSN=… bash scripts/e2e/conflict-accepting.sh --control post-review-asks-implementer
```

`conflict-retro.sh` and `conflict-reviewing.sh` run `conflict-accepting.sh` with `--landing retro` and `--landing reviewing`; its own landing is `accepting`.
They use the same prerequisites, loopback database, private broker and external-service stand-ins as [`conflict-merger.sh`](./conflict-merger.md#conflict-mergersh), through `lib/live-daemon-proof.sh`.
Each runs one named test in `internal/daemon/conflict_after_review_live_test.go` with `-tags e2e`: `TestAForwardMergeInAcceptingAsksNoReviewLive`, `TestAForwardMergeInRetroAsksNoReviewLive` or `TestAForwardMergeInReviewingWaitsForItsChecksLive`.
The driver seeds an implementing issue, then drives the implementer's completion, the tester's pass, the reviewer's technical completion and the review App's approval of H through the daemon.
In `reviewing` GitHub answers H `blocked` while its required check runs, so the round waits on H; otherwise the check passed at H, GitHub answers H `clean`, and the approval moves the issue to `accepting`, and for `retro` the architect signs off.

Step 3 pushes M, a merge of main into H, and GitHub's synchronize, with GitHub answering M `blocked` while its check runs, and the GitHub stand-in holds the daemon's read of M's commit, whose parents judge the move.
While that read is on its way the issue stays where it was and the reviewer and the architect are told nothing.
Once the stand-in answers M's parents, H and a commit of main, and the compares that show main's parent brings something in, the daemon judges the move a forward merge of main: the issue still stands where it was, the reviewer's role topic and live connection take nothing, the architect is told no stuck round, and no review request and no ask to merge the base is logged.
The first scenario uses synthetic heads and GitHub events.
In `accepting` and `retro`, a linked pull request approved in the same round also takes a merge of main, whose move is judged from its own commit;
the later task assertion proves the linked pull request's approval, not the issue's own.
In `reviewing` step 4 waits for GitHub's answer for M to be recorded with its check running, then for two more processed controller ticks, and reads the round still waiting on M and the reviewer's role topic quiet; CI then settles the check passed at M and GitHub answers M `clean`, which moves the issue to `accepting`.
The last step signs off where the architect has not, completes retro at M and starts the merger, whose task names M.
In `accepting` and `retro`, that task says the linked pull request's approval stands at its new head.
Where M's check still runs, the merger's role topic takes nothing across two processed controller ticks until CI settles it, and then takes that settlement.
GitHub's merge of M then moves the issue through `verifying` to `done`, and the reviewer has taken nothing since the approval.

The accepting driver then starts a separate issue on a real Git repository with a bare origin and the plan `implementer reviewer acceptance:owner tester`.
After the review approves the actual task head, a real commit on `main` changes the same line.
GitHub's stand-in reports a confirmed conflict under a strict rule while the issue is accepting;
the daemon must log that it waits for the merger and must not ask the implementer.
The architect signs off, the tester passes and retro completes.
Once the daemon asks the merger to resolve the conflict, the driver acting as that merger clones the task branch, runs `git merge` against `origin/main`, verifies the conflict, resolves it, commits and pushes the merge.
The proof checks both Git parents.
It runs `git diff --check` and reads the resolved file at the merge, then reports the check's settlement through the GitHub stand-in.
After the merger receives the settlement, the driver merges the branch into the real `main` and pushes it, and sends the daemon a GitHub event naming the actual merge commit.
GitHub and CI events remain stand-ins; the Git commits and merges are real.

Each control builds its driver from a scratch copy of the checkout with one rule of the daemon changed (`scripts/e2e/scratch-world/mutate.mjs`, through [`lib/controller-rig.sh`](./lib/controller-rig.md#libcontroller-rigsh)'s `controller_rig_control_driver`), and its run exits 0 only where the driver prints its line:

| control | landing | line |
| :--- | :--- | :--- |
| `approval-exact-head`: an approval stands at its own head alone | `reviewing` | `FAIL step3-a-merge-of-main-lands-in-reviewing at approval-stands-at-the-merge` |
| `approval-exact-head` | `accepting`, `retro` | `FAIL step3-a-merge-of-main-lands-in-<landing> at approval-carries-past-review`: the approval set to no returns the task to testing |
| `linked-approval-exact-head`: the merger's task accepts a linked approval only at its exact head | `accepting`, `retro` | `FAIL step4-the-merger-merges-the-merge-once-its-checks-pass at merger-sees-linked-approval` |
| `carry-ignores-checks`: an approval kept across a forward merge of main waits on no answer of GitHub's for its head | `reviewing` | `FAIL step3-a-merge-of-main-lands-in-reviewing at waits-for-the-merges-checks` |
| `post-review-asks-implementer`: remove the post-review conflict guard | `accepting` | `FAIL step-real-git-confirmed-conflict-after-review at post-review-conflict-waits-for-merger` |
| `told-each-tick`: each controller turn sends every merger in merging a message, and every reviewer in reviewing whose pull request holds a judged move of its head while its head's check runs | `reviewing` | `FAIL step4-the-round-ends-once-the-merges-checks-pass at waits-for-the-merges-checks` |
| `told-each-tick` | `accepting`, `retro` | `FAIL step4-the-merger-merges-the-merge-once-its-checks-pass at merger-waits-for-the-merges-checks` |

In `reviewing` the first control fails on what the daemon does: the round is stuck, and the architect is told so.
Past the review the first control fails in step 3: once the move to M is judged, the daemon sends the task back to testing because the new head has no approval.
The linked-approval control leaves the issue's own approval intact and fails when the merger's task denies the kept approval of the linked pull request.
The check-wait control takes only `reviewing`, since no review round waits on the checks past review; it fails in step 3, where the round ends at the judgement of the move.
The turn control fails the read each landing makes after two processed controller ticks, which shows that read sees what a turn sends.
In `reviewing` it starts sending once the move to M is judged, and step 3 reads the reviewer's topic just after that judgement, so a turn landing in that moment would fail step 3 instead.
The conflict-guard control takes only `accepting`, where the real-Git case runs.

`CONFLICT_ACCEPTING_EVIDENCE_DIR`, `CONFLICT_RETRO_EVIDENCE_DIR` and `CONFLICT_REVIEWING_EVIDENCE_DIR` keep each landing's transcript, proof output, broker log and daemon log, and a control's `run.log` and `mutation.diff`; each defaults to a fresh temporary directory that the script prints.
`LEGION_E2E_NATS_BIN` can name an existing `nats-server`; otherwise the shared harness builds its pinned version.
