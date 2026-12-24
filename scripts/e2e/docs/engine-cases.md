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

## Protected merge train

`engine-cases.sh merger-submits --source CHECKOUT` runs a real architect, implementer, tester and merger against a protected pull request.
Dispatch runs its existing merge bot in land mode, and the rig starts the matching merge-window worker.
The proof requires a draft that the merger makes ready, an architect's delivery binding, a queue event that wakes the merger before its deadline, and a merge by the train's GitHub App.
The proof matches the finalization that Dispatch published to the current merger's own session to a receipt in that session, before the report for its attempt.
If the session has no receipt, an earlier Dispatch publication timestamp proves the message reached its inbox before the report.
A late all-destinations timestamp alone cannot say which destination was late; that case is `UNKNOWN`.
An issue-topic card with the same event ID, or a card whose private recipient cannot be read, is also `UNKNOWN`.
The report must match the delivered pull request, head and merge commit.
The driver reads the delivery record; the merger does not need access to the issue's work record.
The merger's tool calls expose direct merge or native enqueue attempts; they are not evidence of a delivery.
It does not infer a merge from a green check, and an empty observation is not a pass.

Use a dedicated test repository reserved for this run.
Its default branch must allow squash merges and have an active ruleset requiring `merge-bot` from GitHub App `5341240`, with no native merge queue or bypass for the worker App.
The repository must have no open pull requests when the run starts.
Its `.github/workflows/ci.yaml` must run on `automation/merge-bot/**` pushes and report `ci-ok` at the staging commit (or have a single job named `ci`).
Any other required rules or head checks must also pass.
The rig reads these settings; it does not install an App, grant broker access, or change protection.
Do not use the shared smoke repository.

In addition to the [single-node inputs](single-node-acceptance.md), set:

- `SINGLE_NODE_REPOSITORY` to the test repository's `owner/name`, with no default.
- `SINGLE_NODE_IMPLEMENT_APP_ID` and `SINGLE_NODE_IMPLEMENT_APP_SECRET` to a different worker App and its broker GitHub App secret.
  That App needs permission to push the issue branch and create and mark its pull request ready, but no ruleset bypass.
- `SINGLE_NODE_TRAIN_APP_CLIENT_ID`, `SINGLE_NODE_TRAIN_APP_KEY_FILE`, and `SINGLE_NODE_TRAIN_INSTALLATION_ID` to the train App's client ID, a private file containing its PEM key, and its installation ID on this repository.
  The installation needs metadata, repository and pull request reads, Actions reads for staging, contents write for staging and merging, checks write, and workflow write access for the workflow-specific profiles.
- `SINGLE_NODE_TRAIN_BROKER_URL`, `SINGLE_NODE_TRAIN_BROKER_PROXY_URL`, and `SINGLE_NODE_TRAIN_BROKER_CA_FILE` to the broker, its airlock proxy, and the proxy authority's certificate file.
  The host's Google identity must be allowed to mint an identity token for Dispatch's existing `dispatch-writer` purpose account.
- `SINGLE_NODE_TRAIN_PROFILES` to the granted Dispatch land-mode profiles, separated by spaces: `GITHUB_MERGE_BOT_STAGE`, `GITHUB_MERGE_BOT_STAGE_WORKFLOWS`, `GITHUB_MERGE_BOT_LAND`, `GITHUB_MERGE_BOT_LAND_WORKFLOWS`, and `GITHUB_DISPATCH_CHECKS`.
  Dispatch requests those names at startup and refuses land mode if the broker does not serve one on the repository.
  `GITHUB_MERGE_WINDOW_LABEL` is optional and is not a substitute for a required profile.

Run `bash scripts/e2e/engine-cases.sh merger-submits --source CHECKOUT --expect held` first.
This run leaves the bot off, requires a ready, bound pull request, attempts an exact-head direct merge as the distinct worker App, and requires GitHub to refuse it for the missing `merge-bot` check.
The same judge must fail that observation for missing train evidence.
Repeat without `--expect held` to exercise the actual train.
To check an older set of merger prompts, run the same land-mode command with that source checkout; a native enqueue or direct merge attempt fails the case before it waits for a report.
The evidence lives under `runs/merger-submits/`.
`bash scripts/e2e/engine-cases.sh merger-submits --judge OBSERVATIONS.json` replays the judge without contacting any service.

## Engine delivery and close

Run `bash scripts/e2e/engine-cases.sh engine-delivery --source CHECKOUT` with the protected merge train inputs above.
Use the composed source checkout that includes the two-task `architect-a2-e3` fixture, the independent-pass and close readers, and the A2 worker tools.
The case sets two admission slots so the parent and child can both run while the parent's unrelated task merges.
Run one case at a time under the shared single-node rig lock.
Set `SINGLE_NODE_EVIDENCE_DIR` to a new directory for the four control runs and the unchanged run.
Each control builds Dispatch with one Go source overlay and must show its targeted failure before the unchanged case runs.
Use `--control unbound|self|legacy|open --source CHECKOUT` to run just one control.
The standalone judge exits 1 for the targeted failure; the driver proceeds only if it saw that verdict and the control's teardown succeeded.

For an unbound pull request, the issue work record and event say the independent pass is unknown, and the required check in the checks and results reads reports missing evidence.
The unbound control makes that check hold; it does not need to make the train take the pull request, because acceptance also needs a binding.
For the bound pull request, the train holds the exact head when the only attester has the implementer's agent key and takes it after a fresh agent passes.
An ordinary pull request uses its existing assignee acceptance and must not acquire an independent-pass check.

The judge joins the train's exact-head checks and merge journal to Dispatch's bindings, reports, issue events, close basis and close decisions.
It matches the finalization’s private Dispatch publication to the current architect and the issue’s exact delivery event.
It also requires separate task merges before the parent closes, and a child dependency that does not hold the unrelated task.
It checks open and intermediate delivery refusals, a protected carrier that contains the child’s file, a close from a session without custody, a defect held until withdrawal, and the parent's verified and cancelled close decisions.
An empty observer exits 3 as `UNKNOWN`.
Replay a run with `bash scripts/e2e/engine-cases.sh engine-delivery --judge PATH/engine-delivery/observations.json`.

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
