# pod-update-scheduling-report.ts

This read-only Bun command evaluates explicitly selected pod-update claim and round cohorts.
It does not query a service, infer candidates from successful asks, or claim an exhaustive audit.
Input is bounded to 32 MiB and at most 10,000 claim cases and 10,000 round cases.

```sh
bun scripts/e2e/pod-update-scheduling-report.ts report <cohort.json>
bun scripts/e2e/pod-update-scheduling-report.ts controls <fixture-cohort.json>
```

`report` prints a JSON report and a final verdict line.
It exits zero only for `PASS`, one for `FAIL`, and two for `PENDING` or `INCONCLUSIVE`.
Invalid input exits one with its reason.
The report counts selected, eligible, held, failed and inconclusive cases.
The held count includes selected rounds with independently recorded applicable holds, including holds that later cleared.
It reports publication gaps, duplicate enqueues/publications, wrong topics, later post-bound launches and completion observations separately from the scheduling assertions.
A late completion is not a late decision.
A missing due unheld decision fails even when completion was observed later.
A replacement hold on another claim does not excuse a known ready claim's missing ask.

## Input contract

The top-level JSON object has `schema: 1` and the following fields.
Keep the original source evidence beside the assembled JSON.
Unknown input is omitted or marked unknown, never filled from an assumption.

| Field | Meaning |
| --- | --- |
| `source` | `fixture` or `production`. |
| `observationStarted`, `observedAt` | Start and final collection times as RFC 3339 timestamps. |
| `clockKnown` | True only when the collector has established consistent database, daemon and observation clocks. |
| `provenance.revision` | Exact source revision of the tested/running daemon. |
| Production provenance | Also requires `image`, `processStartedAt`, `configuration`, `deploymentEvidence` and `containsMerge: true`; a newer default-branch commit is not deployment evidence. |
| `claims` | Independently selected claim snapshots, including those whose enqueue never appears. |
| `rounds` | Independently selected rounds, including those whose decision never appears. |
| `slowSteps` | Completed slow-step intervals: `step`, `startedAt`, `endedAt`, numeric `seconds`, `sharedSweep: true` for a step that blocks the old shared sweep path. |

Each `claims` element contains:

- Stable `id`, `issue`, `role`, full `claim` token, `session`, `state`, `pod`, and `round`.

- `openedAt`, `lastReady`, `effectiveBound` and `snapshotAt` as RFC 3339 timestamps.

- `selectedBeforeEvents: true` only when selection came from the read-only claim/state cohort before examining successful enqueue evidence.

- `eligibilityKnown: true`, `clockKnown: true`, and `eligible: true` for an unasked, unanswered ready/working/idle role in that round's pod.
  An ineligible selected row instead has `eligible: false` and an `ineligibleReason`.

- `alreadyDelivered`, `alreadyAnswered` and `passedOver` where the independent snapshot establishes them.

- Optional `lostEligibilityAt`, which records a role leaving eligibility rather than silently deleting its case.
  Such a predeadline loss is reported as inconclusive boundary evidence, with no added grace.

- Optional `replacementHeldByOtherClaim`, identifying the other claim whose hold must not remove this ready role from the ask population.

- `enqueues`, an array matched by exact `claim`, `session` and `round`.
  Each entry carries `enqueuedAt`, `roundOpenedAt` and `lastReady` from the structured production enqueue line.
  Fixture entries also carry independently captured `rowAt` and string `rowId`; the enqueue and row times must agree within two seconds.

- `publications`, an array with `at`, `topic` and `round`.
  The expected topic is `notifications.role.<full claim token>`.

The ask deadline is `max(openedAt, lastReady) + 2 minutes`.
Once that deadline has passed, a missing known enqueue is a failure, including H's ready role while a different role remains suspended.
A readiness at or after the effective bound is recorded as near-bound behavior, not given a fresh grace period.
The report does not convert unknown eligibility into a pass.

Each `rounds` element contains:

- Stable `id`, `issue`, `round`, `openedAt`, `effectiveBound`, `selectedBeforeEvents: true`, `holdKnown: true` and `clockKnown: true`.

- `holds`, always an array.
  An empty array is explicit evidence that no applicable preserved hold stood, not missing evidence.
  Each hold names `kind`, `startedAt`, `endedAt` (null while standing) and a source `evidence` description or path.

- `dueAtBound: true` when the selected round reaches its effective bound unheld.
  `lastHoldClearedAt` optionally records the last fixed hold clearing after that bound.
  The decision deadline is the later of those two times plus two minutes, not a new grace period.

- `onlyUnansweredHold: true` when an independent snapshot establishes that only an unanswered role keeps the round before its bound.
  A decision before that bound fails.

- `endedBeforeBound: true` for an answered, settled round decided before its bound, or `endedGone: true` for a round whose pod is confirmed gone.

- `decisions`, an array carrying `decidedAt` and `effectiveBound` from the decision log.

- `completions`, an array of completion observations with `at` and their evidence.
  Completion time has no two-minute limit.

- `launches`, an array with `at`, claim/session identity and evidence, including every observed launch into the pod after its effective bound.

A decision crossing a recorded standing hold fails.
A confirmed gone pod must end without replacement.
Unknown bound, hold, clock, readiness, identity or deployment evidence makes the affected case inconclusive, never a pass.

## Captured fixture controls

The [kind proof](pod-update-scheduling-kind.md) writes `cohort.json` for its main case and H.
Its runner combines those captured cohorts and runs the controls.
The command refuses an input that is not marked `source: fixture`, lacks H's independently selected eligible ready role, or lacks a due unheld round with decision and later completion.
It does not generate successful evidence to make its controls run.

The expected output is:

```text
ok missing-ask: H's independent ready snapshot remains; missing ask FAIL
ok missing-decision: later completion remains; missing due decision FAIL
ok delayed-completion: completion moved five minutes; timely decision PASS
ok missing-input: missing eligibility/bound input INCONCLUSIVE; no pass
pod update scheduling report controls: PASS
```

The first control removes every enqueue and publication for H's eligible ready claim while keeping its snapshot and the other claim's suspension.
The second removes the due unheld round's decision while retaining completion.
The third moves only completion five minutes later and requires the timely decision case to remain a pass.
The fourth independently removes readiness and bound inputs and requires the affected cases to be inconclusive and the overall report not to pass.
If the scheduler proof is still red and supplies no timely decision, the controls report that missing prerequisite instead of inventing a captured positive case.

## Bounded production procedure

1. Resolve the running daemon's image digest and process provenance to an exact source commit, and establish that the commit contains the deployed merge.
   Retain the workload specification/image ID, process start time, source provenance and relevant effective settings.
   Do not substitute a current default-branch revision for the running process's revision.

2. Before looking for successful asks, explicitly choose named issues from the daemon's read-only state/claim listing or an existing observed round-opening event.
   Record why each issue was selected and preserve the complete selected list.
   Record current claim token, role, session, state, pod UID, round, opening, last ready and delivery/answer marks.
   Keep an eligible ready role in the cohort even when another claim is suspended.

3. Re-read those selected claims through the existing read-only operator/state surfaces while the rounds are open.
   With an authorized read-only database connection, the same bounded collection can use the following transaction, supplying the project token and the already selected issue keys through psql variables.
   The query adds no trigger or table and reads no capability or boot-token hashes.

   ```sql
   BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY;
   SELECT clock_timestamp() AS observed_at, token, issue, role, session, state,
          locator, update_round, update_opened_at, last_ready,
          update_tasked_at, update_signalled_at, suspended_by,
          last_turn_start, last_turn_end, activity_at, activity_background
   FROM claims
   WHERE project = :'project_token'
     AND issue IN (:'issue_p', :'issue_q')
   ORDER BY issue, token;
   SELECT * FROM project_pause_pod_holds
   WHERE project = :'project_key' AND issue IN (:'issue_p', :'issue_q');
   COMMIT;
   ```

   Preserve applicable pause/resume and paced-launch let-out evidence from the existing state/store records alongside those snapshots.
   Compute and retain the effective bound from opening plus configured grace plus the actual pause-clock extension.
   Capture independent Kubernetes pod reads for split, unreadable and gone evidence where relevant.
   If any required timing or hold input cannot be established, retain the selected case as inconclusive.

4. Collect the selected rounds' structured enqueue and decision records, completed sweep-step durations and separate replacement-operation durations from the existing daemon log sink.
   Match by issue, round, claim and session, never by role name alone.
   Compare the enqueue line's opening and last-ready fields with the independent snapshots.
   Record publication and duplication evidence separately.
   A queue row observed through a read-only surface can be retained too, but polling that misses a deleted row is not evidence that no enqueue occurred.

5. Record each slow sweep step's full start/end interval and duration.
   The relevant trigger is a step longer than two minutes that blocks the old shared sweep path and overlaps the eligible ask or bound-decision interval.
   Preserve every observed launch into a selected round's pod after its bound and the interval until replacement.
   Do not change or claim safety for that launch path in this check.

6. Assemble the bounded JSON input from those retained sources and run `report`.
   Stop with a pass only after at least one evaluable ask and one evaluable bound decision pass during an overlapping relevant slow step, and all selected evaluable cases pass.
   The trigger cases may come from different rounds.
   Unknown required inputs prevent a pass.

7. End observation after at most seven days.
   No relevant trigger means `trigger not seen in production`, with the check pending; at the final production look use the workflow's not-run outcome.
   A quiet week is not a pass.

This is a deployment check and a named-case production smoke test.
It is not an exhaustive seven-day claim audit, a work-preservation guarantee for later launches, or a replacement-completion latency claim.
The general scheduling proof is the real-process kind run and its failing exact-base, inline-replacement and hold-gate controls.
