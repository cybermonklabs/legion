# blocker-merge.sh

- `blocker-merge.sh`

  two roots handed to Legion each wait on a `blocked_by` blocker the daemon runs and records with its open pull request, driven through the live daemon's Dispatch and GitHub envelopes;
  GitHub's event of one blocker's pull request merged into the other blocker's branch leaves its dependent held;
  GitHub's event of the other's pull request merged into the default branch starts its dependent while that blocker stands in `verifying` and Dispatch shows it not done (INFRA-6366 R14)

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/blocker-merge.sh      # → "blocker merge e2e: PASS in <n>s (evidence: <dir>)", exit 0
LEGION_TEST_PG_DSN=… bash scripts/e2e/blocker-merge.sh --control <blocker-done-only|blocker-any-branch>
```

It uses the same prerequisites, loopback database, private broker and external-service stand-ins as [`conflict-merger.sh`](./conflict-merger.md#conflict-mergersh), through `lib/live-daemon-proof.sh`, and runs `TestARootStartsWhenItsBlockersPullRequestMergesLive` in `internal/daemon/blocker_merge_live_test.go` with `-tags e2e`.
The driver seeds two blockers in `merging`, each holding its tree's slot, on an open pull request the record holds: one onto `main`, the other onto the first blocker's branch.
Dispatch's copy of each row stands at `retro`, and each has a check of its goal whose pass after the merge does not stand yet, so a merge leaves it in `verifying`.
Step 1 publishes Dispatch's events of a person handing two roots to Legion, each blocked by one blocker, and reads both in `admission.blocked`, holding no slot.
Each merge is GitHub's closed event of a merged pull request with its `merged_at`, as Envoy relays it, since a blocker's merge is judged by its time.
Step 2 publishes GitHub's merge of the stacked blocker's pull request into the first blocker's branch, reads that the record holds that merge, its base and its time, and reads its dependent still blocked by it after the settle.
Step 3 publishes GitHub's merge of the first blocker's pull request into `main`, and reads its dependent leave `admission.blocked` and hold a slot, while that blocker stands in `verifying` and the board shows it not `done`; the stacked blocker's dependent is still blocked.

Each control builds its driver from a scratch copy of the checkout with one change to the rule of a finished blocker (`scripts/e2e/scratch-world/mutate.mjs`, through [`lib/controller-rig.sh`](./lib/controller-rig.md#libcontroller-rigsh)'s `controller_rig_control_driver`), and its run exits 0 only where the driver prints its line:

| control | line |
| :--- | :--- |
| `blocker-done-only`: a blocker finishes at `done` alone | `FAIL step3-a-merge-into-the-default-branch-starts-the-root-it-held at starts-at-the-merge` |
| `blocker-any-branch`: a merge into any branch ends the wait | `FAIL step2-a-merge-into-another-issues-branch-ends-no-wait at held-by-a-merge-into-another-branch` |

`BLOCKER_MERGE_EVIDENCE_DIR` keeps the transcript, proof output, broker log and daemon log, and the control's `run.log` and `mutation.diff`; it defaults to a fresh temporary directory that the script prints.
`LEGION_E2E_NATS_BIN` can name an existing `nats-server`; otherwise the shared harness installs its pinned version.
