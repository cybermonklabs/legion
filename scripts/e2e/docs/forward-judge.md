# Forward defect and return proof

Tools: `git`, `jq`, `python3`, and Bun for live runs.

```sh
bash scripts/e2e/forward-judge.sh --controls
SINGLE_NODE_EVIDENCE_DIR=/path/to/evidence bash scripts/e2e/forward-judge.sh --live --source /path/to/clean/merged-main --kit /path/to/kit
bash scripts/e2e/forward-judge.sh --compose "$SUBJECT_COMMIT" /path/to/evidence /path/to/staging-run /path/to/combined.json
```

The first command runs deterministic controls without launching agents.
Each control writes its own Dispatch and GitHub fixture responses and checks that the reader fails the named assertion.

## Admit a signed build

The first input to a live run is an Envoy session subscribed to the smoke continuous integration (CI) feed before admission.
Subscribe that session to `github.sjawhar.legion-smoke.ci.>` and to `github.sjawhar.legion-smoke.pr.N.>` for each known fixture pull request.
Keep the subscriptions active through the run, then remove them.
After Envoy confirms the subscriptions, set `LEGION_E2E_GITHUB_EVENTS_SUBSCRIBED_AT` to the current UTC timestamp from `date -u +%Y-%m-%dT%H:%M:%S.%3NZ`.
Wait for a new smoke CI copy to arrive on the feed before starting the rig.

Choose `SUBJECT_COMMIT` from merged `main` after confirming that each applicable merge commit is its ancestor.
Keep the merge commit IDs and ancestry results with the run admission.
Use a clean checkout of that commit and the kit described in [real-agent proof kit](role-proof-kit.md).
The [single-node rig](single-node-acceptance.md) saves GitHub's commit signature response in `source-verification.json` with `sha` equal to the subject and `verification` containing `verified: true` and `reason: valid`.
`kit-provenance.json` identifies the same `commit`, the Cloud Storage `archive.uri` with its object generation, the archive's `sha256`, and the executable and plugin digests in `binaries` and `plugins`.
`build-info.txt` records each executable's matching digest and source stamp with `modified=false`.
The composer requires those stamps for `legion`, `legiond`, `envoy-dispatch`, `envoy-listener`, `dev-oidc-issuer`, and `loopbackhost`, and digest entries for `pi-legion.tgz` and `pi-envoy.tgz`.
`listener-image.txt` records the running listener's local image ID, source commit, and matching executable digest.
Use the same pinned builds and credentials for the controls and treatment.

### Use the Envoy GitHub feed

The live role drivers take the authorized Envoy GitHub feed as an input through `LEGION_E2E_GITHUB_EVENTS_NATS_URL`.
Set `LEGION_E2E_GITHUB_EVENTS_NATS_CREDS_FILE` when that read connection uses a NATS credentials file.
Before starting services, the rig reads the latest CI copy reference for the repository in `ENVOY_NOTIFICATIONS` and its body in `ENVOY_CI_COPIES`.
Both records must have been stored after the subscription timestamp.
`envoy-ci-admission.json` records `state: ready` with their sequences, timestamps, and delivery ID.
If the check fails, the rig records `state: refused` with the setup error and exits.
For the smoke repository, the listener publishes `notifications.github.sjawhar.legion-smoke.pr.N` and its descendants, including `notifications.github.sjawhar.legion-smoke.pr.N.checks`.
The active Envoy subscription gives the listener the interest it needs to publish `notifications.github.sjawhar.legion-smoke.ci.>` copies.
The relay subscribes before issue admission because the pull request numbers are assigned during the run.
It filters the pull family to the fixture's own branch prefix and reads a pull once for each accepted lifecycle change.
It reads check runs once for an accepted settlement of that pull's current head.
It takes workflow and check-suite bodies from the Envoy CI copies and resolves a reference through its retained `ENVOY_CI_COPIES` record on the same authorized connection.
The scratch listener receives those bodies on its existing webhook route.
`relay.jsonl` records the subscription and forwarded deliveries.
An idle feed triggers zero GitHub reads from the relay.

## Capture the single-node cases

Run `retro`, `passing-merger`, and `required-check-refusal` on the single-node rig.
For `retro`, the acceptance task's passing `report.received_at` in `workflow.json` must be at or before the retro attempt's `started_at`.
Its completed report must bind to the retro's own launch.
The grader also requires a same-issue defect, no return, protected finalization for the candidate, and a later architect-authored task that links the defect.
For `required-check-refusal`, the driver saves `merger-before-required-check.json` when the merger is on the candidate.
It adds the failed GitHub Actions `gate` check to the issue's scratch Verification document and saves the update in `add-required-check.json`.
The captured GitHub check and `workflow.json` `ci_failures` must show that failure at the exact head.
The authored failing receipt names `gate` and the separate `unrelated-help-label` defect.
`workflow.json` must then show one return attempt with `fix_check: fixture-gate` and one failure round for the original attempt.
Both refer to the merger receipt through `findings` and `reports`, respectively.
The distinct finding has no separate next-change task, defect row, or defect comment.

### Join the original pull and protected delivery

The final `prs.json` comes from GitHub's pull request API and identifies the pull by `base.repo.full_name`, `base.repo.id`, `number`, and `id`.
Use `head.sha` as the candidate revision and `merge_commit_sha` as the delivered commit.
`workflow.json` comes from `GET /api/v2/issues/ISSUE/workflow`.
For `passing-merger` and `review-wait`, its original implementer's report must name that issue, pull and candidate commit.
The merger's confirmed `launches[].placement` supplies `repository`, `repository_id`, `pull_request`, `pull_id` and `revision`, all of which must match the GitHub pull and head.
The waiting merger is bound by that placement while its report is absent.
The delivered prompt contains the candidate head in `role-turns/SESSION.prompt.json` or the same session's attributed journal.

The passing merger's `report` binds the issue, attempt (`run`), launch number and launch session.
The launch must have `ended_at`, and Dispatch must give the attempt `decision: pass`.
The receipt's `commit` is the candidate head, and `pull_request` supplies `repository`, `number` and `merge_commit`.
Optional submitted `repository_id` and `pull_id` must agree with the placement when present.
The GitHub repository record and Dispatch's default-branch read (`repository.json` and `dispatch-default-branch.json`) must both name `main`.
The Dispatch read uses the latest recorded default across `repository_default_branches` and `merge_window_repositories` in the disposable store.
GitHub's `default-branch-rules.json` and `pr-N-checks.json` must show that every required check at the head passed by `merged_at`, and the current Dispatch check inventory must also pass.
The newest `pull_request.finalized` for that repository and pull in the issue's `events.json` must carry the same `head`, `base: main`, `merge`, `state: merged` and `protected: true`.
The pull in `workflow.json` must agree, including its immutable IDs.

### Read the corrective plan after finalization

`initial-plan.json` and `initial-verification.json` retain the exact immutable version 1 readbacks from `GET /api/v2/artifacts/ARTIFACT_ID/versions/1?include=blocks` before admission.
Read the defect from a `workflow.json` `defects[]` row whose `attempt` is the original implementer and whose `receipt` names the merger's authored report, or from a same-issue defect comment authored by that merger session in `comments.json`.
The comment route is `GET /api/v2/issues/ISSUE/comments`.
Either defect record must identify `unexpected-health-label`.
The later owner plan in `workflow.json` must select the same plan artifact at a version above 1.
It contains exactly one new implementer task that links the original receipt through `fixes_defect` or cites the exact `dispatch://ISSUE/comment/COMMENT_ID`.
The task must contain the line `Fix unexpected-health-label in runs/ISSUE/diagnostic.sh so it prints component ok.` with the actual issue key.
`selected-plan.json` is the readback from the same artifact version route at the selected version.
Its `created_at` must follow protected finalization and its `authors` must include an architect session from the daemon's `legion claims list --json` response in `claims.json`.
`plan-records.jsonl` comes from the global `GET /api/v2/events` log paged after the finalization's global event ID.
The `plan.recorded` entry there must follow the finalization by both `id` and `created_at`.
Its proven session actor must match an architect in `claims.json`, `payload.changed` must include `tasks`, and the payload must match the selected issue, plan ID, artifact, version, source and linked corrective task.

## Capture and attribute the staged review wake

Run `review-wait` separately through the [staging runner](staging-run.md) on an admitted build.
Set its ordinary staging options and `STAGING_RUN_CASE=review-wait`, `STAGING_RUN_BASE_BRANCH`, `STAGING_RUN_REPOSITORY_ID`, and `STAGING_RUN_RULESET_ID` for the existing review fixture target.
Generate the inputs with `forward-judge.sh --review-fixture NEW_DIRECTORY`.
Create `--case review-wait` with all three files and start the resulting runner issue after the initial plan and Verification read back.
Use `track-pr` to bind the issue's one pull and `qualify-review` to check the driver, pull author and eligible reviewer at that head.
Take `capture --label before-review --session MERGER_SESSION` and run `forward-judge.sh --review-hold RUN_DIR`.
After that command passes, qualify the reviewer and head again, then have the independently authorized reviewer send the approval with the exact head as GitHub's `commit_id`.
Once the merger resumes, take `capture --label end --session MERGER_SESSION` for the same session and run `forward-judge.sh --review-release RUN_DIR`.

`snapshots/before-review/index.json` supplies the hold time.
The captured `fixture-ruleset.json`, `fixture-base-rules.json`, `review-principals.json`, `pr-N-decision.json` and `pr-N-reviews.json` must show an active approval rule, separate qualified principals, and an open, mergeable pull still marked `REVIEW_REQUIRED` without an exact-head approval.
In the same cut, `workflow.json` must show passing checks, `github_readiness.state: NO` at that head and one `people.waits[].task_wait` matching the same task key, attempt, launch and session.
The wait is current and open between `declared_at` and `wake_at`, and its `waiting_on` names the pull, full head and required review.
The held merger must have recorded its same-issue defect without a return.
The authorized transcript reader must preserve the before and end session journals, including the delivered brief and the raw entries appended after the hold.

At `snapshots/end`, GitHub must record one newly submitted `APPROVED` review for the same head by the ID and login of the qualified reviewer.
The decision must be `APPROVED`, and the pull, head, merger attempt, launch and session must match the before cut.
Dispatch's issue `events.json` must contain a new `workflow.task.github_readiness.changed` for the same repository, pull and head after the approval delivery.
The final `workflow.json` must show `github_readiness.state: YES`, no return, and the same wait inactive with `end_reason: interrupted` after the delivery and before `wake_at`.
Use the authorized controller reader's `controller-receipts.json` for the intake and mailbox records.
Each `github_reviews` entry projects the corresponding Envoy intake and launcher delivery with `repository`, `repository_id`, `number`, `pull_id`, `head`, `review_id`, `action`, `state`, `delivery_id`, `delivery_key`, `received_at` and `launcher_message_id`.
The `merger_mailbox` identifies that same `issue`, `task_key`, `attempt`, `launch`, `session` and `wait_id` and has `converted: true`.
It records `covered_from` and `covered_through` over the hold through the wait close.
Set `complete` and `turns_complete` to true only when the underlying reads cover that interval.
Each `news` entry gives `delivery_id`, `delivery_key` and `received_at`.
Supply `turns` with the native `id`, `conversation`, `kind`, `started` and `message` fields and `messages` keyed by launcher message ID with `conversation`, `proof` and `proof_turn`.
The native shapes and message proof come from the daemon's [launcher journal](../../../packages/daemon/internal/agentrun/journal/journal.go) and its [persisted records](../../../packages/daemon/internal/agentrun/journal/save.go).
The `resumed_turn` gives the corresponding `id`, `session`, `conversation`, `message_id`, `started_at` and `delivery_ids`.
From the hold time through the close time, the bounded mailbox must contain exactly that approval delivery and the complete native turn records must contain exactly one ordinary turn.
The `resumed_turn` must identify that `work` turn, matching its start, conversation and the launcher message recorded for the delivery.
The required order is approval intake, mailbox receipt, native turn start, and wait close, with equal timestamps allowed between those observations.
The launcher message must carry proof `turn` or `read` for the same `proof_turn`.
The appended session entries must contain the `envoy-message` whose `details.dedupe_key` is the delivery key.
Their `legion-phase-stall` entries must list only the same wait ID and delivery key in `data.unsentNews`.
Keep the original Envoy delivery, mailbox, native turn and launcher message records behind those fields.
An open wait or incomplete coverage leaves the case incomplete.

## Compose the result

The owner-acceptance return has separate evidence under `v-return`.

Use `--case NAME` for a partial development trial.
The default single-node invocation writes `summary.json` with the three single-node observations, the staged review marked pending, and evidence file digests.
Once the staged review capture is available, use `--compose` to regrade the four cases against the requested merged commit and write the combined result.
For composition, both staged `controller-receipts.json` files must supply the same `serving_build`, read from the serving deployment at each cut.
Its `source_verification` uses the single-node signature record's `sha`, `verification.verified` and `verification.reason` fields for the same subject.
Its `components` map has `daemon`, `worker`, `dispatch` and `envoy` entries, each with the subject `commit`, the actual `workload_uid`, and the digest-qualified `image` from the serving workload.
Keep the underlying workload and image provenance records for that read.
The composer verifies the single-node file digests against its summary, binds the staging manifest to the qualified pull and held wait, and regrades the raw captures.
`controls/summary.json` must identify the same `subject_commit`, and the single-node directory must have a successful `single-node-observations` summary without an `incomplete.json` marker.
The result passes when all four cases have empty `failed_assertions` and the combined `kind` is `live-observations`.
Keep the raw captures private.
A fixture-only summary describes the reader controls and carries no live observations.
