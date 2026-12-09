# Role delivery

This model states the delivery rules of INFRA-6266, spec v11 and plan v48, before the daemon changes that make them true.
The manifest entry is `m-delivery`.
The protocol crosses the daemon, Envoy and the session plugin, so it lives under `tests/models/`.
The permanent replay test, `TestRoleDeliveryModelAgreesWithTheCode`, belongs to p7c.
Its draft and historical checkout are evidence outside this change.

## Files and commands

| File | Contents |
| --- | --- |
| `protocol.qnt` | Input records, the delivery decisions, wait settlement, transition monitors and fault selector. |
| `delivery.qnt` | Search entry, 21 holds, 59 witnesses and 16 named branch tests. |
| `scenarios.qnt` | Unrestricted row 0 and 63 input sequences for rare paths. |
| `ci.qnt` | The shared simulation and exhaustive entry at 13 input events, with action, invariant and observation exports; named tests stay in their defining modules. |
| `deep.qnt` | The same protocol at 32 input events. |
| `branches.qnt` | Another 54 named traces, using the same transitions and monitors. |
| `heldbranches.qnt` | Nine named traces for reviewer floor/head/busy/read refusals, sent-launch fences, callback failure and unnamed-holder credit. |
| `faults/*.patch` | 48 model faults and one Go fault for the replay's negative control. |

Run from the repository root, with the caches and tools under the deployment's scratch directory:

```sh
go -C tools run ./models/cmd/models validate
go -C tools run ./models/cmd/models run m-delivery --depth ci --property everyWaitingRowHasItsBoundAndAction --stage typecheck --stage test --jobs 1
go -C tools run ./models/cmd/models run m-delivery --depth sim --seed 0x626602 --samples 1000 --steps 16 --jobs 1
```

The single property selector on the typecheck/test command leaves out faults that those stages cannot run.
It does not filter the named tests.
The simulation checks all selected holds, witnesses and faults.
No Java or TLC run is made in an issue pod.

## State and time

An execution selects one protocol component: an ordinary role message, gate moves, a hook prompt, a held merge-queue removal, a controller notice, a Dispatch status write, a leave, a review, a production-check message wake, the refusal latch, frames, or store-failure reporting.
Components have separate state; no transition in one component consumes another component's output.
Within a component, every enabled event is offered by row 0, including refusals and changes between attempts.
At least half the samples select row 0; the other samples favor the input sequences in `scenarios.qnt`.
The exhaustive entry uses the same initializer and step relation, not scripts alone.

A row records its kind, payload marks, recipient, wait key, bound, action, continuation, counted wait, told mark, next-run eligibility, attempts and retry delay.
`stored` is publication accepted for that row key, not a claim that the holder read it or that the session store wrote it.
`calls` distinguishes an attempted publication from an accepted one.
The claim view includes released, launching, paced, registered, ready, in-turn, idle, takeover, failed and retired states.
The issue contributes its workflow/phase lifetime, generation and admission slot.
A gate message records its step, move sequence, version and issue generation.
The two gate steps retain separate open/version and move-count state. Only a change of the aggregate standing gate emits a message. Either step's next aggregate move supersedes the preceding consumer-visible message; closing a second step of an already-closed gate emits none.

For outbox bounds, a tick is half an hour.
Two counted ticks reach the message/write bound; hook expiry has its own hour, reset at ready as `keptRoleMessageEnded` uses the later of creation and last ready.
Time held by a pause, the gate or the admission line is excluded.
Backoff remains in seconds: 1, 2, 4, 8, 16, 32, 64, then 64.
A retry shorter than a half-hour tick is a scheduler opportunity rather than another tick.
Keyed waits are not offered again until their event makes them due or their as-yet-untold bound arrives.
After the bound, a continuing keyed row waits for its event rather than spinning at an expired deadline.

The frame limit is reduced to two so a full consumer, a failed flush and a later flush spanning two frames can occur at the smallest size.
The deployed limit remains 1024.
Failure-report time is in minutes, independent of outbox time.
Six claims are necessary for the project's more-than-five threshold.
First failures use claim-index symmetry; subsequent clear/re-failure events can name any previously used claim.
Notice history is never retracted.

## Decisions and source correspondence

Paths below are relative to `packages/daemon/internal/` unless another package is named.
The sources read were the batch base `f1e978e1`, the inventory's referenced production functions, and the prerequisites on `origin/legion/INFRA-4131` (`6e615fb823e928b6def628c2dc22330756fe1635`) and `origin/fix/INFRA-4480` (`6b9247f7b1cd87c6155dc07ef2ed37e7831285ed`).
The latter branch is design input, not a claim that its open review findings are resolved.

| Decision | Reads and results | Source |
| --- | --- | --- |
| `settle`, `runRow` | Run outcome, kind, wait state and lease-commit outcome; finish, permanent follow-up, retry, first-wait record, bound action, row-keyed publication. | `daemon/outbox.go`: `settle`, `retry`, `retryAt`, `finishRefused`; p7a. |
| `roleMessageRun`, `rolePublish`, `owed` | Gate staleness first, successful pause-stop debt, parked launch, released claim and wake ownership, then listener answer; no ordinary message creates a delivery wake. | `daemon/outbox.go`: `roleMessage`, `heldMessageOwed`; `store/pause_stops.go`: `StoppedByAPause`; p7b's `roleMessageWay`. |
| `hookRun`, `deliveryWake` | Move's start/phase/slot, claim end, later-ready hour, wake coming, paced launch and listener answer; typed undelivered end is reported on the issue. | `daemon/outbox.go`: `hookPrompt`; `daemon/kept_role_message.go`: `publishKeptToRole`, `keptRoleMessageEnded`; `daemon/wake.go`: `deliveryWake`; p7b's `moveRound`. |
| `mergeRun`, `heldRun`, `endHeld` | Current workflow lifetime, failed/retired claim, released role's gate, wake, registration, sent-launch minimum, reviewer floor/head/busy/read answers, current-session publication, unnamed-holder credit and refused end callback. | `daemon/merge_queue_removal.go`: `mergeQueueRemoval`, `deliverHeld`, `reviewerAtRecordedHead`, `endUndelivered`; the forward wrapper supplies callback/sent-launch arguments; p7a adds the hour notice without changing the end. |
| `controllerRun` | Relayed changes-request supersession, controller registration and listener identity/liveness answer, lookup failure and publish-time liveness loss. | `daemon/outbox.go`: `controllerNotice`, `controllerHolds`; `daemon/notice_routing.go`: `stillOwed`. |
| `gateMove`, `stale` | Per-step state, aggregate standing transitions and audience sequence, newer approved opening version, holder generation and phase lifetime. | `workflow/gate.go`: `putGateTold`, `tellGateMoved`, `SettleOpening`; p7b's corrected `gateMoveStale` and `gateMoveEnds`. |
| `leave`, `leaveRun` | Whether the leave ends work, delivery-time turn and issue generation; a leave ends the claim's turn only through its deferred suspension. | `workflow/linger.go`: `leave`, root linger and operator paths; p7c's new leave row. |
| `review`, `reviewRun` | Author, state, body, reviewed head and stale mark; branch holder or architect, independent of decision authority. | `workflow/review.go`: `Engine.review`; `intake/decode.go`: review reader; p7c. |
| `message` | A pending production-check role, kept session, one wake and unchanged look schedule. | `workflow/wake.go`: `listenerWake`, `wakeReleased`; p7b. |
| `latchSet`, `heartbeat` | Refusal, holder liveness and failed lookup; successful or refused tool answer. | `packages/pi-envoy/src/registration-state.ts`; `extensions/envoy.ts`; p2. |
| `framesEffect` | Message end, flush capability, failed/successful flush, pending limit and process end. | `packages/pi-envoy/src/unwritten-frames.ts`; `extensions/envoy.ts`; INFRA-5660 v3 R1, p2. |
| `reportEffect`, `reportDecision` | Failure start/clear, minute threshold, hourly marks, five-minute starts, sent notices and burst suppression. | INFRA-5660 v3 R2 and p2's daemon/activity/state/notice work. |

## Requirement map

| Requirement at its approved version | Model statement and actions | Properties or explicit boundary |
| --- | --- | --- |
| R4: a wait records its end, bound and action when it begins | First unsuccessful run captures the table entry; keyed and timed waits differ from an unseen external failure. | `everyWaitingRowHasItsBoundAndAction`. Constructor/type coverage of every Go call is p7a's build with only `wait.On` and `wait.Until`. |
| R4: one recipient once; then the row ends or continues as its kind says | `settle`; a notice is a row of its own; its own bound only logs. A restart retains the told mark. | `aBoundTellsOnce`, `eachKindKeepsItsEnd`. |
| R4: event's transaction wakes the row, no keyed polling | `expedite`, `firedKeys`; due at event or bound, never a backoff poll between them. | `aKeyedRowIsNotPolled`. |
| R4: unseen end keeps doubling retry | Repeated Dispatch 503, listener outages and retries. | `anUnseenEndKeepsItsDoublingRetry`. |
| R4: pause/gate/line time excluded | `tick`, `heldBy`; successful pause-stop debt is separate from current pause state. | `pauseGateAndLineTimeIsNotCounted`. |
| R4: one complete table over every outbox kind, retaining each kind's end | Shared wait entry over the modeled executors; source inventory below lists the current 42 kinds. | Table enumeration and local handlers not executed by this model remain the Go inventory test `TestEveryOutboxKindHasItsWaitEntry` and each executor's tests. See scope boundaries. |
| INFRA-4480 v12 R1, R3(a) | Move-back hook waits for its phase start, even for a live idle worker; no early wake or prompt; gone round ends unpublished. | `hookPromptOnlyAfterItsPhaseStart`; named gone-round and slot-refusal traces. |
| INFRA-4480 v12 R2, R3(b–e), R8 exception | Released + open resume + queued role start waits; no queued start/no wake retains today's end; paced launch waits; ready publication has `keep=false`. | `roleMessageWaitsForAWakeUnderWay`; pause debt is a distinct path. The narrow read/queued-start/read race is a replay boundary below. |
| INFRA-4480 v12 R3(f) | Move back to testing/reviewing does not take a slot early. | Admission's phase/task construction is outside the modeled executors; p7b's named `admit` tests hold those two moves. The hook's slot gate is modeled. |
| INFRA-4480 v12 R4, including round-2 fixes | Aggregate gate mark, generation, newest message and current opening version; no wake; phase-lifetime wait, not the kept prompt's one-hour end. | `onlyTheNewestGateMoveIsPublished`, `aGateMoveReachesItsReleasedHolder`; named traces for a second close, a partial reopening, the final reopening and each step's newer approved version. Merger/news/work-hold/root-architect exceptions keep their own delivery paths. |
| INFRA-3493 v2 R1 and acceptance | Message wakes the daemon-suspended role between looks and reaches its session without moving its look schedule. | `aMessageWakesACheckRole`. Prompt/concepts wording is p7b's documentation check. |
| INFRA-3433 v3 R1 | A work-ending leave tells a role in a turn; ordinary and root leaves share this decision. | `aLeaveTellsOnlyARoleInATurn`. Status text and every producer path are p7c's renderer/workflow tests. |
| INFRA-3433 v3 R2 | Turn and generation checked again at delivery; no released-pod wake. | `aLeaveTellsOnlyARoleInATurn`; named ended-turn and rerun traces. |
| INFRA-3433 v3 R3 | Merged check/operator hold/slot loss/no-start root/check pause tell no worker. | `leave-quiet`; no-work witness and named trace. The callers' classification of each path is p7c's workflow tests. |
| INFRA-3433 v3 R4 | Shared worker prompt names the message and the stop rule. | Text is not a state transition; p7c's worker-prompt grep holds it. |
| INFRA-3128 v3 R1 | App, CI App and person reviews forwarded independently of review-decision authority, with exact author/state/body/head and staleness fields. | `everyReviewReachesTheBranchHolderOrTheArchitect`. |
| INFRA-3128 v3 R2 | No branch-holder session routes the review to the architect; a holder lost before delivery does not drop it. | Same property and architect/fallback witnesses. |
| INFRA-3551 v3 R-latch | Next heartbeat clears refusal only on a readable non-live/absent holder; unknown lookup keeps it; no takeover of a live holder. | `aRefusalHoldsOnlyWhileItsHolderLives`. |
| INFRA-3551 v3 R1, R2, R3 | Refused set says refused and gives the holder and retry behavior; successful set keeps its answer. | `aRefusedRoleSetSaysSo`. Session-id/state/last_seen formatting and the hard-refusal stand-in are the approved p2 bun tests, not a Go publisher test. |
| INFRA-5660 v3 R1 | Message end then resolved flush, thrown flush keeps progress, later flush settles all recorded frames; no-flush compatibility; bounded pending frames; process end requeues them. | `aFrameSettlesOnlyAfterItsStoreWrite`. Plugin/store/ledger and successor delivery are Go-replay gaps held by the five approved bun tests, including the real-host refusing-store test. |
| INFRA-5660 v3 R2 | Failure start/clear, a minute before architect notice, at most once per claim per hour, project burst and retained prior notices. | `aStoreFailureIsToldOnceAfterAMinute`, `aBurstTellsTheControllerOnce`; accepted late-sixth trace below. HTTP schema, state rendering and error/session text are p2's six daemon and three pi-legion tests. |
| R9 | Shared pipeline; witnesses, named traces, planted faults, size table, replay draft and second-reader section. | Exhaustive proof and the independent reading remain merge requirements. No simulation pass is described as proof. |

### Current kind inventory

`record/outbox.go` contains 42 kinds on seven lanes, not the historical 37-kind list and not the stale comment's six lanes.
`merge_holds_changed` is not in that enumeration.
This change does not edit runtime Go, including that stale comment.

| Current kinds | Existing local end/dispatch policy, besides shared settlement |
| --- | --- |
| `dispatch_status`, `dispatch_message` | Dispatch permanent refusal; kind-specific transactional follow-up. |
| `claim_release` | Dispatch permanent refusal, but held/contended answers are waits without the wrapped Dispatch error; the existing hour end remains. |
| `issue_branch` | GitHub branch permanent refusal and once-per-generation notice. |
| `step_record`, `plan_record` | `recordRefused`, not a blanket Dispatch classifier; no-route waits. |
| `design_gates_publish` | Only coded 404 `ISSUE_NOT_FOUND` ends permanently. |
| `role_holders_publish` | Coded 400 or 404 `ISSUE_NOT_FOUND` ends; no-route waits. |
| `gated_steps_publish`, `project_controller_publish`, `close_wait_publish` | Their document/project handlers and ordinary retry; controller registration reread on each attempt. |
| `state_change`, `state_admission`, `state_boot` | Successful batch finishes itself; grant/message refusal drops the row so the next sequence can run. |
| `notice` | Architect route, held-recipient/dead-recipient rules and receipt rehold, not kept-prompt expiry. |
| `controller_notice` | Registered session and live role holder; no old time end. |
| `role_message` | Ordinary/pause-debt branch or conflict held delivery, selected by payload. |
| `hook_prompt`, `phase_ended`, `cap_prompt` | Kept-message flow; hook alone has aggregated undelivered reporting. |
| `update_ask` | Old/answered/already-delivered rounds end; no holder ends without marking asked; write failure retries. |
| `merge_queue_removal`, `merge_forward` | Current workflow/head fence and held delivery; forward-ask callback owns its transactional end. |
| `supervise` | Operation, generation, phase, entry, check, retro and stop fences; successful run settles kept work. |
| `issue_suspend`, `issue_bundle`, `issue_release`, `workspace_remove` | Runtime/store handlers, then ordinary settlement. `issue_bundle` executes a workspace check, not bundle saving. |
| `gate_seed`, `pending_basis_seed`, `reparent_seed`, `task_branch` | Their own read/fact/branch handlers, not the status-write refusal rule. |
| `check_wake`, `check_look`, `check_bound` | Check/look identity and own due/end rules; pause-adjusted look bound stays in its handler. |
| `retro_bound`, `linger_close` | Idempotent generation/retro/linger facts at their existing bounds. |
| `merge_queue_read`, `conflict_confirm` | Existing five-read ladders. |
| `design_changes` | Existing three-attempt unavailable/unread action. |
| `close_read`, `merge_read` | Own read/fact handlers and shared retry. |

## Properties, witnesses and faults

Monitors read before-state, input and after-state independently of the transition.
A fault patch selects one wrong decision through `FAULT`; it changes no monitor.
Witnesses read the delivery state rather than a monitor verdict.

| Hold | Witnesses | Planted faults |
| --- | --- | --- |
| `everyWaitingRowHasItsBoundAndAction` | `aRoleMessageWaits`, `aControllerBoundOnlyLogs` | `table-without-controller-notice`, `unnamed-wait` |
| `aBoundTellsOnce` | `aRoleMessageBoundTells`, `aRemovalBoundTellsAndWaits`, `aControllerBoundOnlyLogs`, `aStatusBoundNoticePassesItsOlderRow`, `aWaitBoundNoticeOnlyLogs` | `told-in-memory` |
| `aKeyedRowIsNotPolled` | `aRoleMessageWaits`, `aGateCloseWaitsForItsHolder`, `aHookWaitsInTheLine` | `keyed-row-polled`, `wake-after-commit` |
| `pauseGateAndLineTimeIsNotCounted` | `aHookWaitsInTheLine`, `aGateHoldExcludesTime`, `aPauseExcludesTime` | `count-paused-time`, `count-line-time` |
| `eachKindKeepsItsEnd` | `aRoleMessageEndsWithNoWake`, `aRoleMessageEndsWithNoHolder`, `aRoleMessageEndsRefused`, `aRoleMessageEndsDenied`, `aHookEndsAtItsHour`, `aFailedClaimEndsItsHook`, `aComingWakeKeepsItsOldHook`, `aMergingExitEndsItsRemoval`, `aRetiredClaimEndsItsRemoval`, `aPermanentStatusRefusalEnds`, `aSupersededRequestEnds` | `write-ends-at-bound`, `hook-ends-while-waking`, `removal-outlives-merging` |
| `hookPromptOnlyAfterItsPhaseStart` | `aHookFollowsItsPhaseStart`, `aGoneRoundEndsItsHook` | `hook-before-start` |
| `roleMessageWaitsForAWakeUnderWay` | `aRoleMessageWaits`, `aRoleMessageArrivesAfterItsWake`, `aPauseDebtReachesItsRole` | `role-message-ends-under-wake`, `role-message-kept` |
| `onlyTheNewestGateMoveIsPublished` | `onlyTheGateOpeningArrives`, `anOldApprovedOpeningEnds`; aggregate-writer named traces below | `gate-stale-published`, `gate-notifies-every-step` |
| `aGateMoveReachesItsReleasedHolder` | `aGateCloseWaitsForItsHolder`, `aGateCloseArrives`, `aTakenOverGateHolderEndsItsRow`, `aPhaseExitEndsItsGateRow`, `aGateMessageWaitsPastItsHour` | `gate-wakes-holder`, `gate-before-ready` |
| `aMessageWakesACheckRole` | `aMessageBringsTheCheckRoleBack` | `look-message-waits`, `message-moves-look` |
| `aLeaveTellsOnlyARoleInATurn` | `aLeaveReachesItsWorkingRole`, `anEndedTurnDropsItsLeave`, `aRerunDropsItsOldLeave`, `aLeaveWithNoWorkTellsNobody` | `leave-tells-idle`, `leave-reaches-rerun`, `leave-wakes-released` |
| `everyReviewReachesTheBranchHolderOrTheArchitect` | `aStaleAppReviewReachesItsHolder`, `aReviewWithNoHolderReachesTheArchitect` | `review-by-app-dropped`, `review-skips-architect`, `review-stale-unflagged`, `review-lost-with-holder` |
| `aRefusalHoldsOnlyWhileItsHolderLives` | `aRefusalEndsWithItsHolder`, `aLiveHolderKeepsTheRefusal`, `aReadFailureKeepsTheRefusal` | `latch-never-clears`, `latch-takes-live-role` |
| `aRefusedRoleSetSaysSo` | `aRefusedRoleSetNamesItsHolder`, `aSuccessfulRoleSetKeepsItsAnswer` | `role-set-says-holding` |
| `aFrameSettlesOnlyAfterItsStoreWrite` | `aFlushSettlesItsFrame`, `aFailedFlushKeepsProgress`, `aLaterFlushSettlesBothFrames`, `aManagerWithoutFlushSettlesAtMessageEnd`, `aFullConsumerOffersNoMore`, `anEndedProcessHandsBackItsFrames` | `settle-at-message-end`, `frames-unbounded`, `frames-dropped-at-exit` |
| `aStoreFailureIsToldOnceAfterAMinute` | `aStoreFailureTellsOnce`, `aQuickRecoveryTellsNobody`, `aNewHourCanTellAgain` | `store-failure-told-at-once`, `store-failure-told-repeatedly`, `burst-tells-architects` |
| `aBurstTellsTheControllerOnce` | `aBurstNamesSixToTheController` | `burst-told-each-minute` |
| `aHeldMessageReachesItsCurrentLaunch` | `aRemovalWaitsBehindItsGate`, `aRemovalReachesItsLaunch`, `anotherSessionDoesNotEndItsRemoval`; the nine `heldbranches.qnt` traces | `held-wakes-through-gate`, `held-before-registration`, `held-elsewhere-delivered`, `held-old-launch-told`, `held-floor-ignored`, `held-head-ignored`, `held-callback-ignored`, `held-unnamed-credited` |
| `aControllerNoticeReachesTheRegisteredController` | `aControllerNoticeArrives` | `controller-unchecked` |
| `anUnseenEndKeepsItsDoublingRetry` | `aRetryReachesItsCap`, `aPermanentStatusRefusalEnds` | `backoff-constant`, `backoff-uncapped` |
| `aRetriedPublishIsStoredOnce` | `aRetryStoresOneCopy` | `keyless-publish` |

## Smallest sizes and named no-op/refusal traces

| Case | Events | Other minimum bounds |
| --- | --- | --- |
| Ordinary message: published, missing/refused/denied holder | 2 | One row, one claim. |
| Released message without a wake | 3 | One row. |
| Message held for an existing wake, then ready publication | 8 | One resume/start and one row. |
| Pause debt survives ready before topic claim | 9 | One successful pause stop and one row. |
| Paced launch keeps a role message | 11 | One resume, parked launch and row. |
| Ordinary message's hour notice reaches architect | 7 | Two rows. |
| Gate close then opening; only opening reaches returned holder | 9 | Two gate rows. |
| Close alone reaches returned holder | 8 | One gate row. |
| New approved version invalidates old opening | 4 | Two gate rows, two versions. |
| Takeover or phase exit ends gate row | 3 | One row. |
| Gate message's bound tells but does not end its phase-lifetime wait | 7 | One message plus notice. |
| Second close; partial reopening; final reopening and stale close | 2; 3; 6 | Two steps; only two aggregate notification rows. |
| Other step's newer approval invalidates its opening | 6 | Two steps, two rows, two versions of the second step. |
| Released slotless hook follows its phase task | 10 | One start, one row. |
| Live idle worker's hook follows its phase task | 4 | One start, one row. |
| Gone round ends hook without waking | 3 | One row. |
| Hook hour, failed claim, or coming wake keeps old hook | 6; 4; 7 | Two ticks for the hour. |
| Hook pause/gate/line exclusion | 5; 5; 5 | One held wait. |
| Held merger through closed gate, resume and registration | 13 | One row and launch. |
| Held merger's bound tells and keeps waiting | 7 | Two rows. |
| Merging exit or retired merger ends removal | 3 | One row. |
| Stored for another session, then current launch | 6 | Two session answers. |
| Controller bound logs only, then later registration/live holder | 10 | One row. |
| Approval supersedes relayed changes request | 3 | One row. |
| Dispatch 503 continues while its bound notice passes it | 7 | Two rows. |
| Notice's own bound logs, no notice-about-notice | 9 | Two rows. |
| Permanent Dispatch refusal | 2 | One row. |
| Exact doubling reaches 64-second cap | 8 | Seven retries and one row. |
| Leave delivered in turn; ended turn; rerun; quiet leave | 2; 3; 3; 1 | Two issue generations for rerun. |
| Stale CI review to holder; no-holder review to architect; holder lost after review | 2; 4; 4 | Two head values. |
| Check-role message arrives without moving next look | 5 | One suspended role and one look. |
| Refusal outlives no holder; live holder; unknown lookup | 5; 3; 5 | Two holder identities. |
| Successful role set | 1 | One role. |
| Flush resolves; failed flush then two-frame recovery; no-flush manager | 3; 8; 3 | Two pending frames. |
| Full consumer is a no-op; ended process requeues pending frames | 3; 2 | Two-frame cap. |
| Failure tells once; quick recovery; six-claim burst; new hour | 2; 2; 6; 4 | Six claims, five-minute window, hourly told mark. |
| Five failures at minute 0, five architect notices at minute 1, sixth at minute 2 | 8 | Six claims and retained notice history. |

The held-message parameter cases need at most nine events: a registered reviewer held by its floor or recorded head and then released; a lower sent launch ended undelivered; equality at the minimum delivered; a callback failure retried under the same stored key; and an unnamed holder accepted with either zero credit or explicit ask credit.

The largest listed sequence needs 13 input events, so `ci` uses that horizon with two issue generations, two gate steps, three gate versions, four row slots, six reporting claims and two pending frames.
The simulator takes 16 steps so the final observation has room after initialization.
`deep` uses 32 events and 48 simulator steps.
The four row slots admit two outstanding aggregate gate messages and their two bound notices; a bound notice cannot create another notice.
The runtime of the exhaustive entry is unmeasured.
R9's smallest-size rule takes priority over plan rule 12's five-minute goal if that run cannot fit.

`branches.qnt` contains named traces for the scripted boundaries.
The additional named tests in `ci.qnt` cover: released-role no-wake, capability refusal, grant denial, gone hook round, taken-over gate holder, failed holder read, full consumer no-op, idle/quiet leaves, registration before launch, a start without a slot, separate gate steps and the architect's minute-0/1/2 decision.
A refused event is tested with `not(canTake(...))`; it is not silently removed from a positive trace.

## The store-failure timing decision

The minute-0/1/2 trace exposed an ambiguity in INFRA-5660 v3 R2.
Five claims begin failing at minute 0 and their architects are told at minute 1.
A sixth begins at minute 2, within the same five-minute window.
No later decision can retract the five notices already sent.

The architect accepted prospective suppression in [decision e132f608](dispatch://INFRA-6266/comment/e132f608-e38d-4bc3-97e6-52cd0995befb): tell the controller once when the sixth start makes the burst, name all six, suppress their unsent architect notices, and retain prior notice history.
`aLateSixthFailureKeepsFiveEarlierArchitectNoticesTest` asserts exactly five architect notices, one controller notice naming all six, and no architect notice for the sixth claim.
This is a decision, not an inferred weakening of the original text.

## Scope boundaries and adjacent protocols

The following details are not represented as independent state transitions and must not be reported as model or replay passes:

- Individual executors of the other current outbox kinds: their shared wait policy belongs here, but their local workflow/runtime/GitHub decisions stay with their existing named tests or adjacent models. The complete-table Go test is p7a's; the model does not import a second copy of the Go enum.
- Boundary error classification, SQL serialization, text truncation, logging levels, batch-state settlement, the schema's constraints and payload validation. They are boundary/table tests, not a second error-policy model. `leaseLost` represents a settle that did not commit; it does not reproduce PostgreSQL's transaction implementation.
- A conflict/merge-forward wrapper's separate workflow transition system. The model includes the delivery callback's refusal, retry and launch credit. The replay also drives the real end transaction, its rollback, PostgreSQL sent-launch credit and follow-up ask; it does not copy the workflow's callback into a second model.
- The ordinary role-message read/queued-start/read race. `underWay` consumes its coherent result. Baseline `roleMessage` has only its first read and returns for a released claim (`outbox.go:2349-2362`); the second-read operation is p7b's new interface. A separate replay control exercises the existing delivery-wake crash repair through the real take and next hook attempt.
- Exact hook words, role-address construction, status/rendering text, per-role undelivered-message aggregation and every leave producer's path classification. The protocol observes routing, one keeper, end and report effects; renderer/workflow tests hold these field/string details.
- Envoy's real stream/consumer and idempotent ledger implementation. HTTP publish acceptance is distinct from session delivery and store durability. A Go HTTP-publisher test cannot establish the TypeScript flush/ledger protocol; INFRA-5660's five bun tests, including the real host's refusing store, hold it. The frame state records pending/recorded/acknowledged/requeued counts, not the ledger's per-event implementation.
- TypeScript refusal-answer parsing and `last_seen` formatting. The real listener does not refuse hard role claims; INFRA-3551's approved stand-in tests reach that client branch. The model's liveness and answer rules remain, but no Go replay pass is claimed for them.
- Session-failure HTTP schema, actual failure claim/state fields and notice text are Go surfaces, not a TypeScript exclusion. Baseline `claim.SessionActivity` declares only `At`, `BackgroundWork`, `Phase` (`claim/wire.go:256-260`); its activity store writes four activity columns and has no failure start/error operation or notification sweep. The replay exercises that existing route and its clear report without inventing the new JSON layout; p2 supplies the absent failure interface.

The claim lifecycle model supplies claim starts, registration, turns and ends.
The issue-pod model supplies admission, pauses, releases and disruption decisions.
The pull-request-fold model owns review decisions and branch/head workflow changes, not the delivery of every review.
The capacity-hold model owns pacing/refusal counting; this model receives a parked launch.
INFRA-6366's role-epoch and ingest-fold rigs extend these protocols rather than introduce a second role-delivery model.
The merge-window model owns verdict publication, outside this model's role-message decisions.

## Findings at 5dd96109

No replay result on the final working copy is recorded yet.
The serialized check batch is intentionally not run by this model authoring step.
Its evidence procedure is `m-delivery-evidence/check-all.sh`; its historical procedure is `m-delivery-evidence/replay-baseline.sh`.
The latter archives `5dd96109c02aa298ac93eeeeada36be58cadc953` and overlays the shared tools, models and replay package.
The existing prepared checkout is evidence only and is not a source of runtime changes.

The draft uses the model's own events through `modelreplay.Quint` and `modelreplay.Replay`, the real PostgreSQL store and outbox leases/`RunOnce`, the shared-store `newPriorityWakeRig`, its controlled clock, workflow facts, and `notify.New` against the HTTP listener rig.
Its identity map stores only generated production row ids, not expected counters or delivery state.
After each event it reads actual rows, attempts, notices, publishes and relevant claim/check state.
The expanded draft contains 30 deterministic model traces plus three existing-interface controls. It compares both gate steps' records and aggregate opening/told state, consumer-visible opening/version/generation delivery, callback rollback/credit/requeue, pause debt history and the committed delivery-wake repair. `interfaces.md` names each baseline-absent operation with its declaration or call-site evidence.
The synchronous outbox takes one initial due-row list, so a notice created during settlement needs another `RunOnce`; production lanes relist automatically.
A younger due architect notice is not held to completion behind an older board status row on backoff.

The following is the draft's **expected difference map**, not observed findings:

| Draft case | Comparison | Owner/test if the expected baseline difference is observed |
| --- | --- | --- |
| `role_no_wake`, `role_publish`, `status_retry`, `controller_identity` | Existing no-wake/publish/backoff/registered-controller controls. | Today's behavior; the controller control also checks the Go negative patch. |
| `role_wake` | Released row waits for the already-owned wake instead of ending. | p7b; `TestARoleMessageToAReleasedRoleWaitsForTheWakeUnderWay`. |
| `hook_line` | Slotless queued phase start permits no hook wake/publication. | p7b; `TestAHookPromptOfAMoveBackFromAcceptingWaitsForTheIssuesSlot`. |
| `gate` | A real design-gate close writes the released holder's row, which waits and wakes nothing. | p7b; `TestAGateMoveToAReleasedHolderWaitsAndWakesNothing`. |
| `gate_open` | A released holder keeps the opening without a wake. | p7b; released-holder gate-move tests. |
| `gate_latest`, `gate_two_steps` | Only the newest aggregate message publishes; closing an already-closed aggregate and reopening only one step emit none. | p7b; `TestOnlyTheNewestGateMoveToAReleasedHolderIsPublished`. |
| `gate_new_approval`, `gate_other_approval` | A newer approved version of the opening's own step invalidates the old opening. | p7b; `TestAnOpeningOutrunByANewerApprovedVersionIsNotPublished`. |
| `gate_generation` | The prior run's message reaches no holder in the new generation. | p7b; `TestAGateMoveOfAnEarlierGenerationMatchesNoRow`. |
| `held_sent_launch` | A supported baseline `MergeForwardMessage.SentLaunch` does not yet fence `deliverHeld`. | Already fixed by #6334, commit `a25d8e2f294e62f430eea723df54804ddc0bedff`. |
| `status_bound` | 503 row continues and writes one architect bound notice. | p7a; `TestAWaitingRowTellsItsRecipientOnceAtItsBoundAndGoesOn`, row (4). |
| `controller_bound` | Its own bound records log/state without recursive notice. | p7a; the controller row of the same bound test. |
| `leave` | Workflow leave creates the in-turn role's leave delivery. | p7c; `TestEveryLeaveTellsTheRoleInATurnToStop`. |
| `review_ci` | Nondeciding stale CI review creates branch-holder delivery. | p7c; `TestAReviewByAnyIdentityReachesTheBranchsRoleHolder`. |
| `check_message` | Direct message wakes the daemon-suspended check role without moving looks. | p7b; `TestAPendingLookRoleIsWokenByAMessageAndKeepsItsLooks`. |

Missing future APIs or compilation errors are interface gaps, never behavioral findings or passes.
The remaining baseline-absent interfaces are the durable wait record/table and bound writer; gate-row metadata and the ordinary-message wake/start second read; reviewer floor/head callbacks (added by #6377); explicit unnamed-holder delivery credit (added by #6334); and the persistence-failure report/storage/sweep. The evidence's `interfaces.md` cites each missing symbol and the baseline branch that cannot reach it.
The existing notice-publication control uses a supported phase-finished notice, not an invented bound notice. The existing activity control writes and clears only the baseline's four activity columns. The held, gate and pause adapters use actual package rigs and stored state.
The historical replay stays in a scratch archive; this authoring step creates no evidence branch or commit.

`faults/code-controller-identity-unchecked.patch` removes the production `controllerHolds` session/liveness guard.
The `controller_identity` replay must then fail on a publish to a live session other than the registered controller.
The permanent Go replay and its manifest check belong to p7c; this model-only entry binds no nonexistent Go test.

## Second reader

No independent second reading of this model is recorded yet.
The pre-merge reading must use a model family that did not author it, and record each finding and its disposition here.

## Local results

Final checks are **NOT RUN** in this authoring step, by the serialized check protocol.
`m-delivery-evidence/check-all.sh` captures every required command and its exit status under the evidence directory.
Earlier development typechecks and sampled/named runs were on superseded drafts and establish no result for this working copy.
Twelve earlier replay-input probes reached all their scripted inputs with seed `0x626602` and an empty `broken` set. They predate the aggregate-gate correction and expanded draft; they establish no result for the current working copy or agreement with Go.
The exhaustive stages have not run in an issue pod.
One authorized untrimmed baseline `go test -c` compile attempt timed out after 600.01 seconds, with no compiler diagnostics or numeric exit status supplied by the tool. It predates the expanded draft and was not rerun. The final script now uses the archive's own `GOWORK` and the formal runner's `go test -trimpath -count=1` convention.

Authoring families: the initial protocol and source research used Anthropic Claude Opus 5.5; the subsequent implementation and evidence work used OpenAI GPT-6.1 after a routing change.
