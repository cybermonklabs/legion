# engine-cases.sh

Run `scripts/e2e/engine-cases.sh --list` to list the daemon cases available in this checkout.
Each daemon case is a shell file directly under `scripts/e2e/engine-cases/`.
Additional arguments go to the selected case.
Live cases use the [single-node rig](single-node-acceptance.md) and its operator session, services and test repository.

Run `scripts/e2e/engine-cases.sh architect-a2-e4 --source CHECKOUT` to check keyed conversations, cancellation and late reports, an architect's wait for a person, sub-owner startup, and acknowledged handover.
The subset case matches the original task's request, attempt and report in the source and claimant records while the source worker continues its separate task.
The handover case restarts Dispatch on the same socket before and after transfer, then observes the original worker's completion and the retained branch.
Use separate GitHub Apps for implementation and review so the preparation-step check can distinguish who opened and who approved its pull request.
The case records Dispatch and daemon reads in the single-node rig's evidence directory.

Run `scripts/e2e/engine-cases.sh dispatch/tap-control` or `scripts/e2e/engine-cases.sh --tier dispatch tap-control` for the same Dispatch-only proof.
The launcher passes through the proof's verdict and exit status; the [Dispatch proof guide](engine-contract.md) gives its prerequisites and evidence files.
Only the combined launcher is in the proof inventory, under `elsewhere`.

`engine-cases.sh a2-mode-probe --source <legion binary> --issue <rig issue>` reads the issue's mode through `legion engine view`.
Run it in the rig directory so the binary reads that rig's `legion.yaml`.
A matching A2 fact prints `PASS`, an observed different mode prints `FAIL`, and an unreadable or missing fact prints `UNKNOWN` and exits 3.
An old Legion build that lacks `legion engine view` therefore cannot give a passing result.

`legion engine events --project <KEY> --after <sequence>` reads one page of Dispatch's typed events.
`--config` selects the file with the Dispatch URL and project settings.
The caller's `AGENT_SECRETS_URL`, `AGENT_SECRETS_MACHINE_IDENTITY`, and identity-specific token variables supply the machine identity.
Dispatch accepts the broker proof for that project's daemon session, not a bearer token.
Use the last printed event's `event_seq` to read the next page.
The command prints one event per line and exits non-zero without printing the page if an event cannot be decoded.

Use `scripts/e2e/engine-cases.sh engine-events --source <checkout>` with Go and the [single-node rig inputs](single-node-acceptance.md).
The command uses the rig daemon's broker identity, not the driver's.
The evidence directory retains the command's JSON Lines in `engine-events.jsonl` and the NATS control in `engine-grants.log`.
The daemon's NATS user and the monitor receive the same event ID, while the equivalent daemon user without the engine subscription grant gets a permission error.

Run `scripts/e2e/engine-cases.sh v-engine-wait-order` with `LEGION_TEST_PG_DSN` to check that review readiness, evidence standing, session facts, and other matching engine events wake registered waits before their deadlines and unrelated events do not.
A session fact wait names the `request_id` and `state` from Dispatch, for example `{"type":"session.fact_recorded","request_id":"00000000-0000-4000-8000-000000000031","state":"running"}`. A matching fact in the same run can satisfy the wait even if it arrived before registration.

Use `--person-answer` to have a scratch Dispatch commit a person's answer between declaring and checking the architect's wait.
Use `--test-first` to apply a real child's status change before declaring the wait, then check readiness after declaration.
The control must print `FAIL`: the wait has not seen a child status change since it was declared.

Run `scripts/e2e/engine-cases.sh dispatch/evidence-wait-order-test-first` for the control. Expect the review and evidence waits to fail and the session wait to pass. Then run `scripts/e2e/engine-cases.sh dispatch/evidence-wait-order` and expect all three to pass.
The live cases start a scratch Dispatch and NATS, not the single-node rig. Dispatch publishes a review round becoming ready, an acceptance becoming unread, and a merger taking its work. The proof applies those messages through the daemon's feed reader.

Run `scripts/e2e/engine-cases.sh engine-first-turn-receipt` with the same test database to check that a launch without a receipt sends no work.
Run `scripts/e2e/engine-cases.sh engine-launch-receipt-recovery` to check that boot adopts a process of an unreceipted attempt, a lost reply retries with the same receipt ID, and each receipted attempt gets one first turn.
These cases do not crash a live daemon.

## E7 admission and slots

Choose a row with `--row`.
A row pass does not pass the full Verification check.
An unreadable build or fixture prints `UNKNOWN` and exits 3.
An observed contradiction exits 1.

| Case | Row | What the row reads |
| --- | --- | --- |
| `v-unplanned-takeover` | `custody-race` | Of two authenticated writes at one issue sequence, one reparent commits and the child stays unclaimed. |
| `v-unplanned-takeover` | `adopted-admission` | Two real architects compete for one queued issue, and the child's own architect starts once after capacity opens. |
| `v-start-once` | `retired-routes` | The pre-retirement CLI changes status on its own rig; the current daemon's old writes have no effect, and the direct Dispatch write changes the same issue. |
| `v-tree-stop` | `local-tree` | The attached root, child and grandchild stop in one Dispatch database transaction while the detached control keeps running. |
| `v-blocker-cutover` | `blocker-edits`, `protected-delivery` | Link-only eligibility changes, close-only admission, recomputation after a restart, and protected admission before close. |
| `v-engine-admission-grant` | `one-slot`, `grant-boundary` | The reservation, a real grant held across an edit, a committed answer lost across restart, and the first architect turn. |
| `v-engine-admission-grant` | `status-only`, `stop-at-receipt`, `boot-repair` | Read the planned experiment arm before the first status-only receipt, observe refusal of each old route's receipt after stop, and restore a deliberately removed committed reservation across boot. |
| `v-engine-issue-slots` | `committed-rank` | The committed rank revision in Dispatch replay, JetStream and the daemon database, and the first turn on the freed slot. |
| `v-engine-issue-slots` | `wait-retains-slot` | A real worker declares a wait while an eligible child is queued; the same reservation and admission time survive the matching wake. |
| `v-engine-capacity-notice` | `dispatch-premise`, `overdue-deadline` | Holder authorization, the daemon's overdue deadline crossing, and one parent obligation after losing the committed answer and restarting. |
| `v-engine-legacy-replacements` | `committed-rank`, `blocker-gap`, `rank-gap` | Observe which architect actually starts, with a missing eligibility or rank event and a later Dispatch event marking the gap; skipping snapshot recovery is the control. |

`--source` names a clean checkout; `--head` gives its full commit.
`--kit` has the meaning in the [single-node rig guide](single-node-acceptance.md#inputs).
The `status-only`, `stop-at-receipt`, `boot-repair`, `overdue-deadline`, `wait-retains-slot`, `blocker-gap` and `rank-gap` rows require a kit whose Legion command was built with `-tags enginefault`.
For `retired-routes`, add `--control-source` at `385ccfb243df64ff10d3ef5fc01a4f097e5af3e9`; use `--control-kit` to provide that build's binaries.
The route-retirement change must be in the current build.

Example for the acceptance tester, in the named shell service which will run and tear down the single-node fixture:

```bash
exec 9>/mnt/nvme/sami/session-tmp/legion-sna.lock
flock -w 7200 9 || exit
leftovers=$(docker ps -a --filter name=legion-sna --format '{{.Names}}') || exit
test -z "$leftovers" || { printf '%s\n' "$leftovers" >&2; exit 1; }
run=$(mktemp -d -p /mnt/nvme/sami/session-tmp)
env TMPDIR="$run" GOTMPDIR="$run" SINGLE_NODE_EVIDENCE_DIR="$run/evidence" \
  GOCACHE=/mnt/scratch/sami/gocache GOMODCACHE=/mnt/scratch/sami/gomodcache \
  scripts/e2e/engine-cases.sh v-engine-admission-grant --row grant-boundary \
    --source "$checkout" --head "$commit" --kit "$kit"
```

Keep the shell and lock alive through the fixture's teardown.
Check the exact compose project and PostgreSQL container named by the run if teardown fails; do not remove anything belonging to another service.
Use the same lock and precheck for the A1 baseline: `bash scripts/e2e/single-node-acceptance.sh --scenario two-merges --expect refused --source "$checkout" --kit "$kit"`.
`refused` is the baseline where A1 refuses a plan with two merging tasks, not an expectation to carry forward once the baseline accepts that plan.

The Dispatch tier uses the scratch PostgreSQL and listener described in the [Dispatch proof guide](engine-contract.md); it does not start the single-node containers.
Use private temporary directories and loopback PostgreSQL on private memory-backed storage.
Supply `ENGINE_CASE_HEAD="$commit"` and, if invoking from outside the checkout being tested, `ENGINE_CASE_SOURCE="$checkout"`.
Select `dispatch/eligibility`, `dispatch/rank`, `dispatch/admission-grant`, or `dispatch/issue-machine`.
These cases compile the test fixture over the named source and verify the build stamp of the scratch Dispatch.
For multiple rows in one private `TMPDIR`, `ENGINE_CASE_CACHE_DRIVER=1` reuses the compiled driver only for the same checkout, source revision, fixture contents and Go build settings.
Each row still starts and checks its own Dispatch and JetStream.
Keep `proof.log`, `tap.jsonl`, and the build and listener records together.

Run the Dispatch-only cutover controls first with `v-blocker-cutover --source "$checkout" --head "$commit" --control premature` and with `--control intermediate`.
The first gives Dispatch the merge setting before removing the hold; the second replaces the qualifying merge with an intermediate merge.
Read the named failure in each `proof.log` before running the same command without `--control`.
The Dispatch row proves admission through the authenticated grant route; it does not start an architect on a daemon.

For the full `v-blocker-cutover` check, add `--launch` to both controls and the positive run.
The full check starts the daemon with a fake runtime, a GitHub stand-in and a test clock.
It verifies that the daemon holds a committed reservation when the runtime starts the architect, and matches that reservation to the grant in Dispatch replay and JetStream.
The early control must fail at `premature-cutover`; the intermediate control must fail at `qualifying-delivery`.
Use a source revision with the daemon's admission runner and its committed reservation projection; the Dispatch-only row is not a substitute.
