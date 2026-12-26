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
| `source` | `fixture`, the one source the command takes: the [kind proof](pod-update-scheduling-kind.md)'s captured cohort. |
| `observationStarted`, `observedAt` | Start and final collection times as RFC 3339 timestamps. |
| `clockKnown` | True only when the collector has established consistent database, daemon and observation clocks. |
| `provenance.revision` | Exact source revision of the tested/running daemon. |
| `claims` | Independently selected claim snapshots, including those whose enqueue never appears. |
| `rounds` | Independently selected rounds, including those whose decision never appears. |
| `snapshots` | Read-only fixture claim observations, including U C before its answer and all U claims after C settles while B stays unanswered. |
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
  The fixture lists every publication of the claim's ask rows, whatever its topic, and leaves `round` empty where the published ask does not name its round.
  A claim with no publication to its expected topic and round counts as one publication gap, each further publication there as a duplicate, and each publication elsewhere or of another round as a wrong topic.

The ask deadline is `max(openedAt, lastReady) + 2 minutes`.
Once that deadline has passed, a missing known enqueue is a failure, including U's ready C while B remains unanswered.
A readiness at or after the effective bound is recorded as near-bound behavior, not given a fresh grace period.
The report does not convert unknown eligibility into a pass.

Each `rounds` element contains:

- Stable `id`, `issue`, `round`, `openedAt`, `effectiveBound`, `selectedBeforeEvents: true`, `holdKnown: true` and `clockKnown: true`.

- `holds`, always an array.
  An empty array is explicit evidence that no applicable preserved hold stood, not missing evidence.
  Each hold names `kind`, `startedAt`, `endedAt` (null while standing) and a source `evidence` description or path.
  The fixture records as a hold each replacement operation of the round that a later decision of the round follows, from the operation's first runtime replacement call to its operation line's `completedAt` or, where its record stood past it, to the end of the last finish of the issue's standing records before the round's next decision, so a decision made while that replacement was in flight crosses it.

- `dueAtBound: true` when the selected round is not over at its effective bound: it reaches that bound unheld, or a recorded hold, such as its own replacement in flight, holds it there.
  `lastHoldClearedAt` optionally records the last fixed hold clearing after that bound.
  The decision deadline is the later of those two times plus two minutes, not a new grace period.

- `onlyUnansweredHold: true` when an independent snapshot establishes that only an unanswered role keeps the round before its bound.
  A decision before that bound fails.

- `endedBeforeBound: true` for an answered, settled round decided before its bound and not decided again after it, or `endedGone: true` for a round whose pod is confirmed gone.

- `decisions`, an array carrying `decidedAt` and `effectiveBound` from the decision log: every decision line of the round, read once observation ends.

- `completions`, an array of completion observations with `at` and their evidence: every runtime replacement call of the issue that ended without an error.
  Completion time has no two-minute limit.

- `launches`, an array with `at`, claim/session identity and evidence, including every observed launch into the pod after its effective bound.

A decision crossing a recorded standing hold fails.
A confirmed gone pod must end without replacement.
Unknown bound, hold, clock, readiness, identity or provenance evidence makes the affected case inconclusive, never a pass.

Pause rounds also retain `pauseClearance` with `source: "pause-gate"`, `lastHeldAt` and `firstClearAt`, plus `activeTurnObservations`.
Each active-turn witness keeps its member's own opening timestamp.
The post-resume opening must equal that member's pre-pause opening and be no earlier than the round's earliest member opening.
The decision's `roundOpenedAt` and `effectiveBound` remain pinned to the earliest opening and its bound; different members need not stamp the same opening.
The clearance bracket comes from direct reads of the atomic pause gate, independently of the scheduler and both ends of the resume request.
Every decision must be after the bracket's upper endpoint and within two minutes of its lower endpoint, so it meets the bound for every possible clearance instant.
Missing or ambiguous clearance, a missing independent post-resume active-turn witness, a turn observed ended before the decision, or a decision entry that does not name the witnessed working session fails as `pause-proof`.
Each active-turn observation requires RFC 3339 `startedAt`, `claimReadAt` and `at` timestamps, ordered as `startedAt <= claimReadAt <= at`.
The fixture stamps `claimReadAt` immediately after its stored claim read and `at` after the later runtime probe.
An absent or malformed `claimReadAt` is refused; neither observation start nor probe completion substitutes for it.
Every claim read completed at or before the decision must retain the original claim, session, generation, process, pod, round, member opening and working turn.
One matching post-resume sample cannot excuse a contradictory pre-decision claim read, whatever their order in the array or when the later probe returns.
Every full observation completed at or before the decision must also retain live activity.
A matching observation may finish after the decision or its deadline without invalidating an earlier timely decision.
A probe that finds the process inactive after the decision does not contradict an earlier matching claim read.
A replacement may end the witnessed turn after the valid decision.

## Captured fixture controls

The [kind proof](pod-update-scheduling-kind.md) writes `cohort.json` for its main case and unanswered-peer round U.
Its runner combines those captured cohorts' claims, rounds and snapshots, runs `report` on them, which must PASS, and runs the controls.
The command refuses an input that is not marked `source: fixture`, lacks U's independently selected eligible tester C, or lacks a due unheld round with decision and later completion.
U C's selected snapshot must precede its answer; separate retained snapshots establish C's later answer and settled report and B's sole unanswered hold.
The head fixture must make C ready at least four minutes before U's effective bound and record its answer and settled report at least two minutes before that bound.
Those are fixture setup margins, not new report deadlines.
Missing either margin makes the head setup invalid; controls retain the readiness margin and independent observations when an answer or report fails.
It does not generate successful evidence to make its controls run.

The expected output is:

```text
ok missing-ask: U C's pre-answer snapshot and later settlement remain; B stays unanswered; missing ask FAIL
ok missing-decision: later completion remains; missing due decision FAIL
ok delayed-completion: completion moved five minutes; timely decision PASS
ok missing-input: missing eligibility/bound input INCONCLUSIVE; no pass
pod update scheduling report controls: PASS
```

The first control removes every enqueue and publication for U's eligible ready C while keeping its pre-answer snapshot, its later answer and settled report, and B's unanswered-hold evidence.
C is the delayed tester of issue `SCHED-10`, and `replacementHeldByOtherClaim` identifies B.
A hold on B is never an exemption from asking C.
The later snapshots retain claim, session, pod and round identity, `answeredAt`, `lastTurnStart`, `lastTurnEnd`, `activityAt`, `backgroundRunning` and state.
The controls require an independent working snapshot of C before its answer, with a nonzero open turn start that matches the later ended turn.
The settled snapshot must have a nonzero end at or after that start and a background report at or after the end.
They also require C's answer after its selected snapshot, a later settled but unanswered B snapshot, and the round's `onlyUnansweredHold` evidence.
The second removes the due unheld round's decision while retaining completion.
The third moves only completion five minutes later and requires the timely decision case to remain a pass.
The fourth independently removes readiness and bound inputs and requires the affected cases to be inconclusive and the overall report not to pass.
If the scheduler proof is still red and supplies no timely decision, the controls report that missing prerequisite instead of inventing a captured positive case.

## Verdict

`report` passes only when every selected evaluable case passes and at least one evaluable ask and one evaluable bound decision pass during an overlapping slow step: a `slowSteps` interval longer than two minutes with `sharedSweep: true`.
The two may come from different rounds.
Without such an overlap the verdict is `PENDING`, never a pass.

The report is no exhaustive audit, no work-preservation guarantee for a launch into a round's pod after its bound, and no replacement-completion latency claim.
The general scheduling proof is the real-process kind run and its failing controls.
