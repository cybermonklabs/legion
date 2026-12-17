# blocker-merge.sh

- `blocker-merge.sh`

  two roots handed to Legion each wait on a `blocked_by` blocker the daemon runs and records with its open pull request, driven through the live daemon's Dispatch and GitHub envelopes;
  GitHub's event of one blocker's pull request merged into the other blocker's branch leaves its dependent held;
  GitHub's event of the other's pull request merged into the default branch starts its dependent while that blocker stands in `verifying` and Dispatch shows it not done (INFRA-6366 R14);
  a second root waits on a blocker Legion does not run, stays blocked while its pull request is open, and starts after a tick reads that pull request merged into the default branch while the blocker is still `in_review`;
  a root that started past a done blocker keeps its slot through the blocker's reopen where the blocker's pull request had merged into the default branch, and gives it back where it had not.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/blocker-merge.sh      # → "blocker merge e2e: PASS in <n>s"
LEGION_TEST_PG_DSN=… bash scripts/e2e/blocker-merge.sh --control <blocker-done-only|blocker-any-branch|blocker-unrecorded-done-only|blocker-unrecorded-read-ends-wait|blocker-reopen-takes-slot|blocker-reopen-keeps-slot>
```

It uses the same prerequisites, loopback database, private broker and external-service stand-ins as [`conflict-merger.sh`](./conflict-merger.md#conflict-mergersh), through `lib/live-daemon-proof.sh`.
It runs `TestRecordedAndUnrecordedBlockerMergeLive` in `internal/daemon/blocker_merge_live_test.go` with `-tags e2e`.
These are whole-daemon scenarios with stand-ins, not kind drivers.
The driver seeds two blockers in `merging`, each holding its tree's slot, on an open pull request the record holds:
one onto `main`, the other onto the first blocker's branch.
Dispatch's copy of each row stands at `retro`, and each has a check of its goal whose pass after the merge does not stand yet, so a merge leaves it in `verifying`.
Step 1 publishes Dispatch's events of a person handing two roots to Legion, each blocked by one blocker, and reads both in `admission.blocked`, holding no slot.
Each merge is GitHub's closed event of a merged pull request with its `merged_at`, as Envoy relays it, since a blocker's merge is judged by its time.
Step 2 publishes GitHub's merge of the stacked blocker's pull request into the first blocker's branch, reads that the record holds that merge, its base and its time, and reads its dependent still blocked by it after two more processed controller ticks.
Step 3 publishes GitHub's merge of the first blocker's pull request into `main`, and reads its dependent leave `admission.blocked` and hold a slot, while that blocker stands in `verifying` and the board shows it not `done`;
the stacked blocker's dependent is still blocked.

The unrecorded-blocker scenario hands a root to Legion blocked by an issue it does not run.
The root remains blocked across two more processed controller ticks while the attributed pull request is open.
GitHub's stand-in then reports it merged into `main`, and the proof requires the root to leave `admission.blocked` and hold a slot while the blocker is not done.

The reopen scenario runs no controller turn, so the read the daemon makes as it applies each reopen decides the slot.
Dispatch's event log of each blocker it seeds is created at `todo`, moved to `in_review`, and moved to `done` at sequence 3, and Dispatch attributes one pull request to it, which GitHub's stand-in answers closed an hour before.
The first blocker's pull request merged into `main`; the second's closed unmerged.
Step 1 hands a root to Legion blocked by the first blocker, and reads it take a slot with one cut on that blocker at sequence 3.
Step 2 publishes a person's move of the first blocker from `done` to `in_progress` at sequence 4, and reads the root keep its slot past the next owed admission pass, with no cut left.
Step 3 does the same with a second root and the second blocker, and reads that root give its slot back, with no cut left.

Each control builds its driver from a scratch copy of the checkout with one change to the rule of a finished blocker (`scripts/e2e/scratch-world/mutate.mjs`, through [`lib/controller-rig.sh`](./lib/controller-rig.md#libcontroller-rigsh)'s `controller_rig_control_driver`), and its run exits 0 only where the driver prints its line:

| control | line |
| :--- | :--- |
| `blocker-done-only`: a blocker finishes at `done` alone | `FAIL step3-a-merge-into-the-default-branch-starts-the-root-it-held at starts-at-the-merge` |
| `blocker-any-branch`: a merge into any branch ends the wait | `FAIL step2-a-merge-into-another-issues-branch-ends-no-wait at held-by-a-merge-into-another-branch` |
| `blocker-unrecorded-done-only`: an unrecorded blocker finishes at `done` alone | `FAIL step2-that-issues-merge-into-main-starts-the-root at starts-at-the-merge` |
| `blocker-unrecorded-read-ends-wait`: a blocker finishes once a controller turn has read its pull requests, open ones among them, so the turn's read of the unrecorded blocker's open pull request starts its root; this fails the read made after two turns | `FAIL step1-a-root-waits-on-an-issue-legion-does-not-run at root-held-after-ticks` |
| `blocker-reopen-takes-slot`: `blockers.MergedWhileStood` answers that no blocker merged while a root stood past it | `FAIL step2-its-reopen-keeps-the-started-slot at keeps-its-slot` |
| `blocker-reopen-keeps-slot`: `blockers.MergedWhileStood` answers that every blocker merged while a root stood past it | `FAIL step3-a-reopen-of-a-done-unmerged-blocker-takes-the-slot at gives-its-slot-back` |

`BLOCKER_MERGE_EVIDENCE_DIR` keeps the transcript, proof output, broker log and daemon log, and the control's `run.log` and `mutation.diff`; it defaults to a fresh temporary directory that the script prints.
`LEGION_E2E_NATS_BIN` can name an existing `nats-server`; otherwise the shared harness installs its pinned version.
