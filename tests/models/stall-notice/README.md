# Stall-notice model

This model states when the Legion daemon tells a role that its issue's pull request conflicts with its base, and when it does not.
It is the first part of dispatch://INFRA-6565: the daemon's path.
Delivery through Envoy's pull-request topics to sessions outside Legion is outside this directory's scope.

The model states the conflict-notice policy of the daemon on `main`, including cybermonklabs/legion#6233 (dispatch://INFRA-6559) and the explicit listener hand-off opt-out in `notify.publish`.
On `main` the tester and the reviewer run serial steps; the joined tester and reviewer steps of cybermonklabs/legion#7675 are not on `main`, and the model states none of them.
The rules of `main` at 824cea7ea76f, before #6233, are the constant `MAIN_RULES`, which only the scenarios turn on, and the planted faults.

## Files

| File | What it holds |
| --- | --- |
| `stall_notice.qnt` | The model: GitHub, Legion and the transport as the environment, the daemon's reads and steps, the outbox, the claims, the witnesses and Told. |
| `stall_notice_fast.qnt` | Small CI safety, simulation and temporal fixtures; their scopes are listed below. |
| `stall_notice_checks.qnt` | Deep exhaustive and simulation instances. |
| `stall_notice_fixtures.qnt` | Shared pure phase, rule and bounded-scenario definitions. |
| `stall_notice_conformance.qnt` | The unchanged daemon Go conformance instances, isolated from the deep instances. |
| `stall_notice_test.qnt` | Deterministic runs for the claims, each with its Go behavior identified beside the case. |
| `cases_on_main.qnt`, `cases_on_merge.qnt` | #3924's testing attempt of 2026-11-28, replayed under each rule set. |
| `traces/` | A captured run of the daemon's end-to-end conflict test, its conversion to a run of this model, and its control. |
| `faults/` | The planted faults, each a patch of the daemon's part of `stall_notice.qnt` that breaks the one property the manifest names. |

## What the model states

Each daemon action is one fact the daemon applies, one read of GitHub, or one run of an outbox row.

| Model action | Go code it states |
| --- | --- |
| `applyHeadEvent` | `intake.PullRequestSynchronized`; `classify.advance`; `workflow.mergeForwardLanded`; the read it owes (`workflow.askMergeState`, `mergeStateOwed`). |
| `applyBaseEvent` | `intake.BasePush`; `workflow.basePush`, which records `PullRequest.BaseMoved` and owes a read of each open pull request on the base: a ladder, or for an issue in merging one read (`classify.MergeStateReadOnce`, `BaseRead.Once`, the model's `ONCE`), which climbs no ladder because a head in the merge queue answers `unknown` for as long as it is queued. |
| `read`, `readWith` | One read of GitHub (`daemon.readMergeState`, `climbMergeState`, the base's batch `readBase`, `readHandedOff`, `readIssuesAtStart`), with the rules read a CONFLICTING answer carries (`applyMergeability`, `readBaseRules`). Every read follows a newer head GitHub shows (`followHead`), and the synchronize it applies owes a ladder of its own. A start read of an issue in merging is its one read (`ladderAtStart`). An `unknown` answer to merging's one read, after a base push or at the start, hands the head to its base's follow reads (`readChunk`, `followOnBase`), which the model's `LADDER` states, so a conflict GitHub computes after it is still read (`aMergingBaseReadFollowsAnUnknownAnswerTest`). A read of the pull request alone that finds the head conflicting where the decision reads the head's checks (`classify.ConflictReadsHeadChecks`) makes a second call, for GitHub's whole GraphQL answer (`readMergeabilityAnswer`, `readWholeAnswer`); a base's batch makes none, as its answer carries the checks. The model's read is one read either way, and its answer carries the checks: the reads replay holds the code to one merge state for each of the model's reads, and to the second calls beside them. |
| `confirmRow`, `confirmRowWith` | The durable second read (`daemon.conflictConfirm`, `conflictReadLeft`, `intake.ConflictConfirmDone`), which follows a newer head as every read does. |
| `applyRead` | `intake.PullRequestMergeability` and `workflow.Engine.mergeability`: two-read confirmation, `classify.ConflictNeedsMerge`, `technicalReviewNeedsMerge`, `mergeForward`, `tellConfirmedConflict`, and `finishDeferredReview` after a decisive read. |
| `tick` | 30 seconds of the daemon's clock (`mergeStateLadderWait`); the first read's wait is two ticks (`conflictConfirmWait`). |
| `restart` | A daemon restart: the reads held in memory are lost, and `readIssuesAtStart` reads every open pull request the record holds, and the branch of each task that has started with none recorded (`taskBranchesUnrecorded`), whose open pull request it records as the opened its webhook would carry (`issuePullRequest`) and reads. |
| `deliver` | The outbox: `deliverHeld` for merge-forward rows (`leftMergeForwardAt`; a withdrawal by `withdrawalLeft`, which delivers it with no ask recorded where a merge forward stands, but not to the agent of the implementation step the task stands at) and for the conflict notice (`outbox.conflictRoleMessage`; `workflow.ConflictNoticeAt` and `matchesConflictNotice` fence it; `ConflictNoticeEnded` records on the pull request's `record.ConflictNoticeState` that the assignment received it). |
| `launchWith` | A role's session starts; its ready (`workflow.claimReady`, `conflictNoticesAtLaunch`, `replayConflictNotice`) queues the notice assigned to it again where it still applies, once a launch (`tellConflictAgain`). |
| `readyAgain` | Repeated readiness of the same live session (`claimReady`): the role's launch identity is unchanged. `Notice.sentLaunch` and `Ask.sentLaunch` prevent another notice or already-delivered ask in that launch. Hold messages can be queued again separately. |
| `moveTo` via `advance`, `moveBack` | A worker's completion and the move it makes (`workflow.handoff`); `workflow.Engine.mergeForwardOnEntry`, `withdrawUnowed` and `tellConfirmedConflict`, which assigns a notice that reached no session to the new phase's owner; the handoff read (`readHandedOff`), owed only after a worker's handoff. Worker and architect moves may precede a recorded pull request; a reviewer decision requires it. |
| `review` | A new technical handoff at the head, without a decision (`workflow.handoff`, `technicalReviewReadOwed`). A confirmed conflict with no owed ask sets `ReviewDecision.DeferredStuck`; another handoff at the same head is allowed. |
| `expireReviews` | `workflow.expireDeferredReviews`: the entry sweep after `classify.NullMergeableTellAfter` consumes pending review deadlines and sends the undecided-review notice unless an owed merge ask covers it. The deadline survives restart. |
| `stopAccepting`, `acceptForwards` | The Envoy listener, as the environment: for one stretch of a behaviour of a scenario that the instance's `INTERRUPTIONS` names, it refuses each forward to a live holder, then accepts forwards again. |
| `refuseWith` | One outbox run whose forward the listener refuses: `notify.ErrNotDelivered` (`receipt_timeout` or `delivery_failed`), `notify.ErrRefusedByHolder` or `notify.ErrPublishDenied`. `deliverHeld` keeps the retry of a conflict notice and of each merge-forward row; `noticeAnswered` keeps the retry of a merge forward's `checks-red` notice while its conflict is owed, finishes another architect notice that the holder refuses or the grant denies, holds a copy of one the holder did not confirm (`reholdNotice`), and retries one that never reached the server. |

`CONFLICT_NOTICE` (`merge-conflict-notice`) is the architect's `checks-red` notice
from `workflow.Engine.mergeForward`, which carries the conflict it tells (`record.Notice.Conflict`).
Its reason names the captured head and says that it conflicts with its base. The distinct
model kind identifies that reason source; arbitrary `checks-red` notices are not conflict
evidence. A live receipt counts only for that head and its architect-owned conflicting
standing phase. `ownerConflictNoticed` retains this receipt separately, so
`toldWithoutConflictNotices` checks the narrower NOTICE/ASK/HOLD-only predicate.
Before each publish the notice executor reads whether that conflict is still owed
(`workflow.MergeConflictNoticeAt`, the model's `conflictNoticeStillOwed`): the issue stands in
the notice's phase, its pull request is open at the notice's head with a confirmed conflict, and
the merge forward of that head is owed. A notice whose conflict is no longer owed ends unread;
one whose conflict is owed keeps its row through every refusal of the listener, so in accepting
before a later planner, where this notice alone tells the architect, a refusal leaves the
architect untold only until the listener takes a forward again
(`aRefusedArchitectConflictNoticeIsKeptWhileItsConflictIsOwedTest`,
`aKeptArchitectConflictNoticeEndsOnceANewHeadLeavesItUnowedTest`).

`headMoved` follows `workflow.mergeForwardLanded`: a landing tells the phase's worker,
including the merger in merging, but asks for no new reviewer approval. The engine replay's
`mergeForwardLandsInMerging` run compares the whole outbox at that boundary; the model test
`aForwardMergeAfterApprovalAsksNoNewReviewTest` rejects an extra review ask. `MAIN_RULES`
alone retains the historical review request for the old-rule scenarios.

The three kinds of hold are distinct. `env.paused` is the operator's project pause, once in a
behaviour of a scenario that the instance's `INTERRUPTIONS` names: `record.pauseHolds` still
prevents notice, role-message and merge-forward rows from being claimed. `rec.held` is an issue
hold whose owner comes from `record.StandsAt`.
`HOLD` is the merge-forward message to a worker, governed by `record.MergeForwardHolds`.
None is the removed merge-holds document or its `merge_holds_changed` publication.

The role-holder set sent to Dispatch is a separate `role_holders_publish` row
(`store.EnqueueRoleHolders`, `outbox.publishRoleHolders`). Its in-flight requeue is handled
by `record.finishLease`; conflict messages still use `deliverHeld` and credit the named
receiving launch. The delivery replay runs those conflict rows through the current lease
claim and finish, but does not model publication of the role-holder set itself.

Phase-task adoption waits (`supervise.Machine.adoptionHeld`, called by `sendPending`)
delay a task's working-copy adoption, not the GitHub record, read debt or role-message
delivery that this model reads. A live registered session can receive a conflict notice
while its phase task waits. Boot admission's `admissionReconcileBound` bounds the initial
`workflowRuntime.reconcile` call; `restart` models the later `readIssuesAtStart` pass, not
boot readiness or admission duration.

The environment: a push to the head or the base changes freely whether the head conflicts; GitHub computes `mergeable` later and answers `unknown` until then (`compute`); a `pull_request` workflow does not start on a conflicting head, and CI that ran stays (`runCI`); a rules read can fail; a role's session starts or ends; the pull request closes and reopens; and the listener refuses forwards for a stretch, then accepts them (`stopAccepting`, `acceptForwards`).

## Claims

"Told" is a delivery to a live session that holds the role, never a queued row.
The owner of a phase is the worker `record.Issue.WorkerAt` names for `record.StandsAt` (`phase.RoleFor`'s role, and at `step` the role of the running step), or the owning architect where it names none (`conflictNoticeRole`).
The delivery oracle `watch.delivered` is immutable `(issue, head, role, phase)` history,
separate from queued rows and the per-launch receipt set. `rec.launches` tracks a
launch identity for each role. Notice and ask deliveries credit their separate
`sentLaunch` fields, mirroring `record.ConflictNoticeState.SentLaunch` and
`record.MergeForward.SentLaunch`. An owed ask can replay at a later launch, not again
after delivery in the same launch.

The only stall cause in this directory is a confirmed merge conflict. The other causes
and the outside-Legion subscriber are separate models, not unproved rows of this one.
Every row also obeys the confirmation, eligibility, once-per-head and delivery checks
in the property catalog below. A queued notice is not a witness of delivery.

| Phase | Cause | Who is told | By what | When | How many times | Who is not told | Properties | Witnesses |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| admitted | confirmed conflict | architect | notice | second read; next eligible outbox run | one owner/phase for the head; once again at each later launch there | nobody for a base push alone | `told`, `toldInTime`, `noticeToOwner` | `toldInAdmitted` |
| awaiting_person | confirmed conflict | architect | notice | as admitted | as admitted | no worker: the task has not started, and no merge forward stands | `told`, `toldInTime`, `noticeToOwner` | `toldInAwaitingPerson`, `noReceiptInAwaitingPerson` |
| awaiting_children | confirmed conflict | architect | notice | as admitted | as admitted | no worker is asked solely for the base push | `told`, `toldInTime`, `noticeToOwner` | `toldInAwaitingChildren` |
| planning, before implementing | confirmed conflict | planner | notice unless an owed ask covers it | as admitted | as admitted | implementer is not the planner's notice recipient | `told`, `toldInTime`, `noticeToOwner` | `toldInPlanning` |
| planning, after implementing | confirmed conflict | planner | notice unless an owed ask covers it | as admitted | as admitted | previous worker does not get the planner's notice | `told`, `toldInTime`, `noticeToOwner` | `toldInPlanning` |
| implementing | confirmed conflict | implementer | ask when `ConflictNeedsMerge` gives a reason; otherwise notice | second read; next eligible outbox run | ask while owed; delivered ask replays only at a later launch; notice for the head and later launches | no duplicate notice in one launch | `told`, `toldInTime`, `onceForEachHead` | `toldInImplementing`, `askedInImplementing` |
| testing | confirmed conflict | tester | notice; never ask or hold | as admitted | as admitted | tester is not held; implementer is not asked | `roundGoesOn`, `noAskInRound`, `told` | `toldInTesting`, `askWithdrawnOnEntry` |
| reviewing, before the technical review | confirmed conflict | reviewer | notice; never ask or hold | as admitted | as admitted | reviewer is not held; earlier implementer ask is withdrawn | `roundGoesOn`, `noAskInRound`, `told` | `toldInReviewing`, `askWithdrawnOnEntry` |
| reviewing, after the technical review | confirmed conflict | implementer when a concluded rollup has unread rules or a missing required result; otherwise reviewer | ask and reviewer hold for those two reasons; otherwise conflict notice | second read; merge decision waits for concluded checks, but the conflict notice does not | ask while owed; delivered ask replays only at a later launch; notice for the head | neither unread nor running checks cause an ask; a red result is present, not missing; a strict base alone does not cause this ask | `told`, `toldInTime`, `toldOnlyConfirmed` | `askAfterReview`, `toldInReviewing` |
| step, a deployment-defined role's step | confirmed conflict | the role of the running step (the model's checker, then linter) | ask to the implementer and hold to the step's worker when `ConflictNeedsMerge` gives a reason; otherwise conflict notice | second read; next eligible outbox run | as implementing; a notice that reached no session moves to the next step's role when the task moves on | the role whose step ended (`conflictStepLeft`) | `told`, `noticeToOwner`, `noticeFollowsOwner` | `toldInStep`, `noReceiptInStep` |
| accepting, final step | confirmed conflict | architect | notice unless an owed ask covers it | as admitted | as admitted | previous worker does not get this notice | `told`, `noticeToOwner`, `noticeFollowsOwner` | `toldInAccepting` |
| accepting, before a planner | confirmed conflict | architect | merge-forward's head-bearing checks-red notice when an ask is owed; otherwise conflict notice | second read; next eligible outbox run | merge-forward notice with its ask; conflict notice follows its head/launch rules | later planner does not get this phase's notice | `told`, `noticeToOwner`, `noticeFollowsOwner` | `noReceiptInAcceptingBeforePlanner` |
| retro | confirmed conflict | implementer | notice unless an owed ask covers it | as admitted | as admitted | architect is not retro's notice recipient | `told`, `noticeToOwner` | `toldInRetro` |
| merging | confirmed conflict | merger | merge-next ask | confirmation or move into merging; next eligible outbox run | while owed; delivered ask replays only at a later merger launch | implementer is not merging's ask recipient | `mergerAsked`, `told`, `toldInTime` | `mergerAskedOnEntry` |
| held at a standing phase | confirmed conflict | owner of the standing phase | that phase's notice or ask; a pause withholds delivery | queued by phase policy; delivered when its delivery conditions permit | same head/owner/phase and launch rules | hold does not change the owner; `awaiting_children` and `awaiting_person` cannot be held | `noticeToOwner`, `noticeDeliveredOnRun`, `deliveryAgrees` | `toldInTesting` |
| phase change | undelivered conflict | next phase's owner | notice reassigned on entry if no owed ask covers it | at the move; next eligible outbox run | once for the head; no owner was told before the move | ended phase's owner; its stale row ends undelivered | `noticeFollowsOwner`, `onceForEachHead`, `told` | `noticeDropped`, `toldInReviewing` |

`TestStallNoticeReadmeNamesEveryClaim` reads `phase.All`: each member has a row above, or a row
below that names why it has none, and a member with neither fails the test.

| Phase left out | Why |
| --- | --- |
| `verifying` | The workflow enters it from the merge (`workflow.merged`): the pull request is merged, not open, and `conflictNoticeOwed` requires an open pull request. |
| `done` | Out of the workflow (`record.InWorkflow`): `conflictNoticeOwed` and `tellConfirmedConflict` tell nobody. |

`technicalReviewUnknownChecksStillTellsReviewerTest` keeps `toldInTime` unchanged:
unknown checks defer the merge decision, not the confirmed-head notice. The separate
undecided-review notice waits for a decisive read or the entry sweep's deadline.
`aDecisiveReadFinishesTheDeferredReviewTest` and
`deferredReviewSurvivesRestartAndUnknownUntilItsDeadlineTest` exercise both endings.
A MERGEABLE read clears an undelivered conflict assignment with its confirmed mark;
a reopen preserves only a delivered assignment at that head, and a final head move
clears the old head's assignment (`workflow.mergeability`, `pullRequestOpened`,
`putPullRequest`).

Daemon role messages set `listenerwire.MessageBody.Handoff` to `false` in
`notify.HTTPPublisher.publish`, which `Publish` and `PublishKept` both call; the listener's `mayHandOff` rejects that opt-out
before trying a stopped session's daemon subject. With no live holder the publish
cannot count as delivery, and the notice waits for a live launch. There is no
agent-lane consumer in `intake.OpenConsumers` and no eventual hand-off-consumption
premise. `noticeWaitsForTheSessionTest` covers waiting and delivery at the later
launch. `onceForEachHead` continues to count only independent live receipts.

The property catalog maps every checked claim to a witness or its negative control.
The manifest distinguishes a safety property (`hold`), a temporal property (fairness
below), a required reachable observation (`witness`), and a Go conformance check.

| Property | Kind | Claim | Witness or control |
| --- | --- | --- | --- |
| `onceForEachHead` | hold | Actual deliveries for one issue/head name one owner/phase; each launch once. | `toldTwoHeads`, `oneNoticeAcrossBasePushes` |
| `toldOnlyConfirmed` | hold | Notices and asks name a head confirmed by two CONFLICTING reads at least a minute apart. | `confirmedAcrossRestart`, `unknownThenConfirmed` |
| `noOlderRead` | hold | A read older than an applied read is dropped. | `lateReadDropped` |
| `markFollowsGitHub` | hold | A MERGEABLE answer clears the head's confirmed conflict. | `clearedAndReturned` |
| `noticeToOwner` | hold | The queued notice names the current phase's owner. | `toldIn*` |
| `noticeEligible` | hold | A new notice has the current open head, an issue in the workflow, and no covering owed ask. | `toldInTesting`, `askedInImplementing` |
| `noticeDeliveredOnRun` | hold | An eligible notice delivers on its next row run with a live owner. | `toldInTesting`, `noticeDropped` |
| `roundGoesOn` | hold | Testing and technical review in progress queue no conflict ask or hold. | `toldInTesting`, `toldInReviewing` |
| `noAskInRound` | hold | Entry to testing or reviewing withdraws the old implementer ask. | `askWithdrawnOnEntry` |
| `mergerAsked` | hold | A confirmed conflict in merging has a merger ask owed. | `mergerAskedOnEntry` |
| `mergedClean` | hold | GitHub does not merge a conflicting head: an environment assumption. | `mergerAskedOnEntry` |
| `toldInTime` | hold | Confirmation queues the applicable notice or ask unless delivery already covers it; an owed ask still has an actual row or receipt when replayed across phases. | `toldInTesting`, `askedInImplementing`, `mergerAskedOnEntry` |
| `toldInTimeWithoutAcceptance` | violate | Told in time with only its premise that the listener accepts the first forward removed: a run whose first forward is refused and whose next is accepted. | `toldInTimeWithoutAcceptance` |
| `askDeliveredOnRun` | hold | An eligible ask reaches its live role at the next run of its row. | `askedInImplementing`, `mergerAskedOnEntry` |
| `pauseHoldsOutbox` | hold | No modeled outbox row runs while the project pause stands, even if the row is stale. | `toldWithoutResume` |
| `noticeFollowsOwner` | hold | A notice that told no session follows the phase's owner on a move. | `noticeDropped`, `toldInReviewing` |
| `livenessHeadDomain` | hold | The quantified head domain contains every head an instance can reach. | `toldTwoHeads` |
| `told` | hold, temporal | A stable open conflicting head eventually tells an owner of a phase it stood in, by a delivered notice, ask or hold. | `toldIn*`, `askedInImplementing`, `mergerAskedOnEntry` |
| `toldCurrentHead` | hold, temporal, CI only | Equivalent recurring current-head receipt check beside the original per-head `told`; the first-head-only delivery fault breaks it. | `toldDespiteALostEventCurrentHead`, `toldWithout*CurrentHead` |
| `toldDespiteALostEvent` | violate, temporal | Without the no-loss premise a conflict can stay unread and untold. | `toldDespiteALostEvent` |
| `toldWithout*` | violate, temporal | Removing one fairness premise, or ignoring delivered holds or the architect's head-bearing merge-forward notice, allows an untold stable conflict. | `toldWithout*` |
| `toldDespiteALostEventCurrentHead` | violate, temporal, CI only | The lost-event control of the current-head form: without the no-loss premise its conflict can stay untold too. | `toldDespiteALostEventCurrentHead` |
| `toldWithout*CurrentHead` | violate, temporal, CI only | Each premise-dropping and message-list control of `told`, checked against the current-head form, which each must refute. | `toldWithout*CurrentHead` |
| `noReceiptIn*` | violate, temporal | Each owner path in the temporal fixtures reaches a live notice, ask or hold receipt; the counterexample to each never-receipt control is its witness. | `noReceiptIn*` |
| `engineAgrees` | hold, Go | Workflow records, rows, phases, reads and selected refusal probes follow the replayed model; the action catalogue states the probe scope. | `toldIn*`, `askAfterReview`, `askWithdrawnOnEntry` |
| `deliveryAgrees` | hold, Go | Outbox row runs match the model, including absent holders and pauses. | `toldInTesting`, `noticeDropped` |
| `readsAgree` | hold, Go | Scheduler reads match what model histories owe. | `confirmedAcrossRestart`, `unknownThenConfirmed`, `lateReadDropped` |
| `capturedTraceAgrees` | hold, Go | The captured end-to-end conflict run converts to a run of the model that the model accepts, the committed run is that conversion, and the model refuses each drop-event control at its declared step. | `capturedTraceAgrees` |
| `readmeNamesEveryClaim` | hold, Go | Every phase/cause row names existing checked properties and witnesses. | `readmeNamesEveryClaim` |
| `modelControls` | hold, Go | With the pinned Quint run directly, `livenessHeadDomain` catches an inadequate head bound and no inert comment, and the model's tests detect deleted scenario messages, a removed notice queue mark and an extra reviewer ask after a forward merge lands. | `modelControls` |

`TestStallNoticeReadmeNamesEveryClaim` checks row identities, not a phase word before a
comma. Its in-memory controls delete the post-technical-review row, replace its property
with `missingProperty`, and use the unmatched pattern `missingProperty*`; all must fail.
Two more controls reject an underscored missing name and an unquoted name beside a valid reference.
To see the first two failures directly, run in `packages/daemon`:

```sh
STALL_NOTICE_README_CONTROL=row-removed go test -p 2 -count=1 -run '^TestStallNoticeReadmeNamesEveryClaim$' ./internal/workflow
STALL_NOTICE_README_CONTROL=missing-property go test -p 2 -count=1 -run '^TestStallNoticeReadmeNamesEveryClaim$' ./internal/workflow
```

## Traces

`traces/` holds runs of `scripts/e2e/conflict-no-takeover.sh` as data.
The driver (`conflict_no_takeover_trace_test.go`) records the seed, pushes, GitHub answers,
Envoy publishes and daemon logs, in order.
`TestStallNoticeCapturedTraceAgreesWithTheModel` in
`packages/daemon/internal/workflow/stall_model_captured_trace_test.go` converts these
observations into a Quint run. After every step it compares each issue's phase, the
outbox, GitHub's answer, and the logged first read and confirmed conflict.
A reviewer's launch reads its pull request for the base its diff starts from (`readReviewBase`),
and the daemon applies no merge state from that read, so the conversion leaves out a REST read
after which the daemon logs a reviewer's launch before any merge state of that pull request.
The conversion retains the former Python converter's bytes, including its historical header.
The test first removes each control's named events. Quint must refuse that run at the
declared event, and the test prints the step and model state.
It then requires the committed run to match a fresh conversion and requires Quint to accept it.
The formal-models job runs this Go test through its `captured-trace` entry.
Run it from `packages/daemon` with the pinned Quint on `PATH` and `QUINT_HOME` set:

```sh
go test -p 2 -count=1 -v -run '^TestStallNoticeCapturedTraceAgreesWithTheModel$' ./internal/workflow
```

## Fairness

`told` is conditional liveness, not a wall-clock delivery guarantee. `<>` means
eventually and `[]` means always. At CI, the original `told` checks each issue and
bounded head with `<>[] stuckAt(issue, head) => <> ownerTold(issue, head)`.
A head replaced before receipt has a false antecedent: this is not an obligation
to deliver every transient head. `livenessHeadDomain` checks the quantified bound.

CI also checks `toldCurrentHead`: for each issue,
`[]<> (!stuckAt(issue, currentHead) || ownerTold(issue, currentHead))`.
CI checks each of `told`'s eleven controls against this form too
(`toldDespiteALostEventCurrentHead` and `toldWithout*CurrentHead`), so each premise is shown
necessary to both forms. Deep binds `told` and its controls to this current-head form;
it does not repeat the CI-only comparison properties.

The forms agree because GitHub heads increase within a finite scenario bound
(`pushHeadWith`) and joined owner credit is durable (`settleOwnerReceipts`).
An older replaced head cannot stay current. For the final head, any credited
receipt stays credited; removing a hold credit also adds a receipt credit for
the same issue and head. If receipt ever holds, the recurring current-head
predicate holds thereafter. If it never holds, both formulas require the head
not to stay stuck. A single eventual receipt at whichever head was current
at that earlier time would be weaker and is not the deep formula.

`weakFair(action, vars)` means an action that stays enabled eventually runs.
The clock uses `strongFair(tick, vars)`: it eventually ticks if it is enabled
infinitely often, even when read batches enable it only intermittently.
This preserves the bound that answers apply before the next tick without
allowing those batches to stop time. The finite environment limits do not
require a person to push or complete a worker. These are the eight fairness
conjuncts:

| Conjunct | Premise | Control that removes only this conjunct |
| --- | --- | --- |
| `fairEvents` | Each issue's pending head event and the pending base event eventually apply. | `toldWithoutEvents` |
| `fairGitHub` | GitHub eventually computes each issue's mergeability. | `toldWithoutGitHub` |
| `fairReads` | Each issue's owed read, durable confirmation and pending answer eventually run. | `toldWithoutReads` |
| `fairTicks` | The strongly fair clock eventually ticks across finite read batches, so a first read can become a minute old. | `toldWithoutTicks` removes clock fairness; fault `weak-clock-starved-by-reads` replaces it with weak fairness and permits a stopped clock. |
| `fairOutbox` | Each issue's eligible pending outbox work eventually runs; a run's forward may be refused. | `toldWithoutOutbox` |
| `fairSessions` | The owning role eventually has a live session; after the bounded crashes it remains live. | `toldWithoutSessions` |
| `fairResume` | A bounded project pause eventually ends; every modeled row kind is held until then. | `toldWithoutResume` |
| `fairListener` | The listener at last accepts a forward to the live holder (`acceptForwards`): the holder confirms in time, advertises the delivery mode, and the listener's grant allows the forward. | `toldWithoutListener`: the listener refuses every forward from some point on, each refusal keeps a role message's retry, and a live owner stays untold. |

`told` assumes all eight and `healthy` (no event lost for good). Each of the eight
fairness-removal controls retains `healthy` and the other seven conjuncts.
`toldDespiteALostEvent` retains all fairness but removes `healthy`.
`toldWithoutHolds` retains the whole premise but counts only notices and asks:
after a technical review, the implementer's ask cannot tell the reviewing owner;
the reviewer receives the merge-forward hold naming the conflicting head instead.
`toldWithoutConflictNotices` retains the same premise but excludes the architect's
head-bearing merge-forward notice. Its counterexample is accepting before a later
planner: the implementer receives the ask, while that notice tells the architect.
All eleven controls require counterexamples. The immutable receipt histories bind the
head, recipient and phase; an ask to an unrelated role cannot establish `told`.
`aReviewHoldTellsTheReviewOwnerTest` and `checksRedTellsNonfinalAcceptanceArchitectTest`
exercise the two message-list controls.

Both temporal modules include small, stable-head cases for admitted, awaiting-person and
awaiting-children architects, planning before and after implementing, accepting with and without
a later planner, the checker's deployment-defined step, retro and merging, in addition to the
implementing, testing and reviewing cases.
The thirteen `noReceiptIn*` controls must each produce a counterexample that reaches the
named owner's receipt. `noReceiptInAccepting` requires final acceptance;
`noReceiptInAcceptingBeforePlanner` requires acceptance before the planner.
`ownerReceiptAt` requires no forward or backward phase moves in its fixture, so its joined
receipt cannot come from another phase. R3 counts the source-bound architect notice
alongside conflict-role notices, asks and holds. Disabling live delivery leaves every never-receipt control true;
removing the new owner-path fixtures leaves their controls true too. Neither queues nor
an unreachable initial phase can satisfy these checks.

The measurements in this section, and the deep and CI columns of "TLC time bounds", are of the
draft model of cybermonklabs/legion#6416, before the listener's refusals, `awaiting_person`,
`step` and the merging one-read were added. This model's `ci` runs are the head column there and
the legs' times in "Instances, and which tool checks what".

The [paired CI run](https://github.com/cybermonklabs/legion/actions/runs/46493034866/job/142117475817)
used two TLC workers and a 3 GiB heap, including the replacement-head fixture.
The diagnostic controls checked **old OR current**, so each counterexample makes
both forms false on the same behaviour, not on two unrelated traces.

| Paired check | Distinct states | Seconds | Result |
| --- | ---: | ---: | --- |
| Original `told` | 38,442 | 63.84 | holds |
| Current-head form | 38,442 | 56.59 | holds |
| First-head-only delivery fault | 38,310 | 74.32 | both refuted |
| Base read past implementing fault | 30,219 | 68.65 | both refuted |
| Weak clock fault | 3,701 | 41.80 | both refuted |
| Lost-event control | 38,442 | 76.12 | both refuted |
| Without events | 3,550 | 42.17 | both refuted |
| Without GitHub computation | 4,079 | 41.29 | both refuted |
| Without reads | 7,803 | 43.10 | both refuted |
| Without ticks | 4,471 | 40.94 | both refuted |
| Without outbox runs | 38,442 | 78.42 | both refuted |
| Without sessions | 38,442 | 80.28 | both refuted |
| Without resume | 38,442 | 77.84 | both refuted |
| Without hold credit | 38,442 | 80.06 | both refuted |
| Without architect conflict-notice credit | 38,442 | 76.41 | both refuted |

The [unrestricted replacement-head fixture](https://github.com/cybermonklabs/legion/actions/runs/46500262791/job/142143319473)
uses the actual single-flight CI scenario, without the first-receipt gate. It
has 6,084 states: original Told holds in 48.56 s and the current-head form in
48.07 s, with two workers and a 3 GiB heap. These are whole-check costs, not
an inferred increment to the combined CI job.

The [deep current-head run](https://github.com/cybermonklabs/legion/actions/runs/46500262791/job/142143319730)
used four TLC workers and a 12 GiB heap. It includes every CI temporal fixture,
the larger head and session cases, and two issues sharing one base push. Each
negative row below is the required counterexample, not a model failure.

| Deep check | Distinct states | Seconds | Result |
| --- | ---: | ---: | --- |
| Current-head `told` | 7,574,136 | 3,634.50 | holds |
| Base read past implementing fault | 265,928 | 107.26 | caught |
| Weak clock fault | 12,709 | 47.07 | caught |
| First-head-only delivery fault | 297,975 | 106.22 | caught |
| Lost-event control | 14,806 | 44.45 | counterexample |
| Without events | 16,633 | 45.61 | counterexample |
| Without GitHub computation | 14,069 | 45.90 | counterexample |
| Without reads | 23,525 | 44.69 | counterexample |
| Without ticks | 15,527 | 44.70 | counterexample |
| Without outbox runs | 307,695 | 104.92 | counterexample |
| Without sessions | 313,554 | 105.07 | counterexample |
| Without resume | 291,619 | 105.54 | counterexample |
| Without hold credit | 567,555 | 169.17 | counterexample |
| Without architect conflict-notice credit | 544,012 | 169.26 | counterexample |
| No admitted receipt | 52,734 | 44.91 | counterexample |
| No awaiting-children receipt | 51,629 | 44.35 | counterexample |
| No planner-first receipt | 85,927 | 46.62 | counterexample |
| No planner-last receipt | 63,176 | 45.54 | counterexample |
| No implementing receipt | 107,599 | 47.41 | counterexample |
| No testing receipt | 51,594 | 44.59 | counterexample |
| No reviewing receipt | 53,648 | 45.11 | counterexample |
| No final-acceptance receipt | 52,056 | 45.20 | counterexample |
| No acceptance-before-planner receipt | 56,419 | 45.36 | counterexample |
| No retro receipt | 51,427 | 44.50 | counterexample |
| No merging receipt | 51,716 | 44.80 | counterexample |

The [gated first-head control](https://github.com/cybermonklabs/legion/actions/runs/46493034866/job/142117475680)
allows replacement only after the first head's receipt. Both correct forms hold
on its 59-state healthy graph (38.61 s and 39.61 s). A fault allowing delivery
only for head zero refutes old OR current on one 57-state behaviour (37.67 s).
The wrong `<>[] stuck-current => <> received-current` form still holds on that
faulty graph (37.87 s): its earlier head-zero receipt satisfies the consequent.
That diagnostic job deliberately reports the missed fault; it is the control's
expected result. Both production CI forms retain the first-head-only, base-read
and weak-clock fault checks.

## Lost events

The webhook redelivery sweep (`redeliver.Sweeper`,
`packages/envoy/internal/dispatch/redeliver/sweep.go`) retries a failed event for
72 hours after its first failed attempt, then expires it. The model's lost-event
action means that this event will never arrive, including that expiry case; it does
not claim to simulate 72 hours of retry attempts.

Run the CI temporal instance's counterexample with the pinned tools on `PATH`:

```sh
scratch=$(mktemp -d)
printf '%s\n' '{"workers":1,"maxHeap":"-Xmx3G"}' > "$scratch/tlc.json"
(cd tests/models && quint verify stall-notice/stall_notice_fast.qnt --backend=tlc \
  --main=stall_notice_fast_live --temporal=toldDespiteALostEvent \
  --tlc-config="$scratch/tlc.json" --server-endpoint=localhost:8888 --verbosity=3)
```

TLC reports `Temporal property q_temporalProps was violated` and `found a
counterexample` (exit 1). One returned trace is condensed below; state order can vary:

| TLC state | Action | What it leaves |
| --- | --- | --- |
| 1 | init in implementing | head 0 is clean; its synchronize event is pending; implementer is live |
| 2–5 | compute, apply head event, capture clean answer, conclude missing checks | the MERGEABLE answer is in flight; no read remains owed |
| 6 | `pushBaseWith(Map("A" -> true), true)` | head 0 now conflicts; base event is lost/expired (`spent.lost = 1`), not pending |
| 7 | compute | GitHub knows the conflict; daemon has no confirmed conflict, owed read, notice or ask |
| 8 | apply the captured clean answer | the daemon records MERGEABLE head 0 while GitHub's head 0 now conflicts; no new read is owed |
| 9 | stutter forever | open head 0 stays conflicting, implementer stays live, `watch.told["A"]` stays empty |

The clean answer was captured before the base move and applied after it. With the
base event lost, no later event owes another read.
All eight fairness premises hold on the infinite suffix: no read or row is enabled to
run. The issue is unheld throughout this trace.
A later head/base push, worker handoff or restart could owe a new read, but none is
required. No periodic reader is assumed. Thus the conflict caused by the expired
event can stay untold even while the daemon and owner are healthy.

## INFRA-3164's handoff ladder

dispatch://INFRA-3164/spec#b-r-handoff-ladder asks that a handoff's read that answers `unknown` climb the ladder.
`readHandedOff` (`packages/daemon/internal/daemon/issue_reads.go`) still queues no ladder, and the model states that (`HANDOFF` reads once).
The outcome the requirement wanted, an owner told of a conflict that stands at a handoff, holds through the head move's and the base push's ladders: `told` covers it, and `confirmedAcrossRestart` and `unknownThenConfirmed` are its witnesses.
The move back to implementing it named is the rule dispatch://INFRA-4374 replaced.

## Rates the bounds rest on

The fixed half-open window is **2026-11-22T10:29:26Z to 2026-11-29T10:29:26Z**
in `cybermonklabs/legion`. The `stall-rates` command of
[`packages/daemon/internal/testmodels/stallrates`](../../../packages/daemon/internal/testmodels/stallrates) reproduces the measurements;
[`rates/expected.json`](rates/expected.json) records every checked number and phase
sequence. The head-push script and cohort come from the
[conflict-case research](dispatch://INFRA-6565/artifact/real-conflict-cases-md)
and [head-push research](dispatch://INFRA-6565/artifact/head-pushes-md).
Percentiles below use nearest rank; medians use the middle pair for an even population.

| Quantity | Fixed population / method | Result |
| --- | --- | --- |
| Merged PRs | all merged in the window, every base | 965, including 190 `legion/*` |
| Pushes to `main` | distinct `mergedAt` seconds, excluding PRs whose historical base was not `main`; one merge-queue batch is one push | 593; 168 hourly buckets: median 3, p90 6, max 11 |
| Time between `main` pushes | 592 gaps | median 9.825 min, p90 43.4 min, max 176.55 min |
| Merged `legion/*` PR lifetime | the fixed 190 PRs, all bases; `mergedAt − createdAt` | median 7.9322 h, p90 148.0814 h, max 406.4986 h |
| Head pushes per merged `legion/*` PR | same 190; commit/force-push history plus head-branch check suites; capped at merge | median 7, p90 64, max 187; 4,175 total |
| Head pushes while open | same, excluding pushes before `createdAt` | median 5.5, p90 56, max 186; 3,844 total |
| PRs open on `main` concurrently | all 5,846 PRs created before the window ends; replay close/reopen/base-change events, GitHub's own retargets among them; 1,530 overlap the window on `main` | 168 samples at the start of each hour: median 393, p90 414, max 435; continuous event-sweep peak 442 |
| Phases with a PR open | fixed sample: [#3924](https://github.com/cybermonklabs/legion/pull/3924) / dispatch://INFRA-1588, [#5996](https://github.com/cybermonklabs/legion/pull/5996) / dispatch://INFRA-4115, [#5985](https://github.com/cybermonklabs/legion/pull/5985) / dispatch://INFRA-6322, [#6234](https://github.com/cybermonklabs/legion/pull/6234) / dispatch://INFRA-6180; clip each step to the window and PR's opening | 60 instances: implementation 24, testing 22, review 10, acceptance review 2, retro 1, merge 1; per PR 25 / 21 / 12 / 2 |

The phase sample is the four issues in the conflict-case research, not an estimate
over all Legion PRs. Planning before a PR opens is excluded; a running step is clipped
at the window end. The raw Dispatch histories and PR opening times are committed.
Concurrency includes all authors, not only Legion branches, and uses history, not a
present-day `is:open` search. `capture` checks the historical PR count against a separate
GitHub search, and checks every event page's `filteredCount`; an empty, capped or unread
population is UNKNOWN and fails. It then commits the 1,540 histories a number reads: each PR
open on `main` in the window and each merged PR, whose base history decides its push; the
other 4,306 change no number. Merges into another base do not count as `main`
pushes. Distinct merge timestamps are a main-push estimate: they do not recover direct
pushes or distinguish two batches merged in the same second. Check suites are evidence
of a pushed head, not a complete GitHub reflog: the
method can miss a head first pushed to another branch (at least eight in this cohort).

From the repository root, with authenticated `gh` and `dispatch` available:

```sh
scratch=$(mktemp -d)
# Set GH_BIN to an authenticated gh wrapper's path when it is not the gh on PATH.
go -C packages/daemon run ./internal/testmodels/stallrates/cmd/stall-rates capture --data "$scratch" &&
go -C packages/daemon run ./internal/testmodels/stallrates/cmd/stall-rates heads "$scratch/heads" 3924 4206 &&
cp "$scratch/heads/per_pr.tsv" "$scratch/head-pushes.tsv" &&
go -C packages/daemon run ./internal/testmodels/stallrates/cmd/stall-rates check --data "$scratch"
```

The last command prints `rates: all fixed-window measurements match expected.json`
or exits 1 at the first changed number or sequence. The scripts make at most four
concurrent calls and leave 5,000 calls in GitHub's budget. A network/authentication
failure is UNKNOWN, not a matching rerun. A rerun may reveal deleted history or a
measurement defect; investigate the difference rather than regenerate expectations.

`heads` keeps each commit's check suites in `OUTDIR/cache` and reads them from there before it
calls GitHub. A run that a rate budget stops leaves the unread pull requests UNKNOWN and exits 1;
the same `heads` command with the same OUTDIR then reads only the commits not yet kept. The read
makes one REST call for each of the 6,050 commits with a check suite, plus the commits the chain
walk follows, so under a Legion session's REST allowance of 1,500 calls an hour
(`github_session_rest_budget`, `docs/deployment.md`) it finishes over several runs, each after the
allowance renews.

CI checks the committed captured inputs with `stallrates.Check` and compares every printed
Result cell above with that summary with `stallrates.CheckReadme`, both in
`TestStallNoticeReadmeNamesEveryClaim/rates`; changing a number in any of the eight cells fails
that check. The controlled base-change/reopen, non-main-merge, empty-population,
window-boundary, changed-number and per-cell cases are the `stallrates` package's own tests. CI
does not call GitHub or Dispatch. The full network rerun above is opt-in outside CI; its final
comparison uses the same expected file. `stall-rates summary` prints all baseline numbers.

The bounds represent cases in this traffic, not its whole population:

- A head can be pushed many times while a conflict stands. CI includes two successive
  head IDs, deep includes three, and deep simulation permits IDs 0 through 3. No cutoff is
  claimed equivalent to the unbounded daemon.
- Hundreds of PRs can share `main`. Deep TLC has two active issues; the fast CI
  instances have one. Deep simulation has six, exceeding the scheduler's five-PR
  batch boundary. These are tested finite cases, not a symmetry proof reducing
  442 PRs to six.
- Main moves repeatedly while a head lives. Deep simulation admits 30 base pushes; CI and
  deep exhaust only their bounded fixtures. `oneNoticeAcrossBasePushes` witnesses
  deduplication across repeated pushes; it does not prove a count beyond two irrelevant.
- The observed phase loops explain why phase changes, moves back, planner steps and
  launch redelivery belong in the fixtures; a single straight-line round is not enough.

## Instances, and which tool checks what

The bounds are scenarios (`SCENARIOS`): each starts the issue in some phases under some rules, and limits what the environment does in a behaviour (heads, base pushes, lost events, restarts, failed rules reads, moves back and forward, closes, sessions that end, and issue-hold changes).

Each scenario also chooses its active issues, task line, initial holds, duplicated
event delivery and maximum in-flight answers per issue (`Scenario.maxInflight`,
copied into `Env.maxInflight`). Inactive issues start done/closed without events,
sessions or reads. Single-flight fixtures cover stable-owner paths, the CI head
replacement and the deep shared-base case. The larger deep head case and the
read-order fixtures permit two answers. This is a read-concurrency bound, not
a reduction of the scheduler's five-pull-request GraphQL batch.

The `ci` depth runs in two legs, `quint` (the typecheck, the simulator and the exhaustive check,
with their faults) and `go` (the Quint tests and the Go tests). On a 4-vCPU runner the draft's
whole fast check needed 1,268 to 1,382 CPU-seconds (profile-fast, runs R1 to R4), more than the
1,200 CPU-seconds one runner holds in its 300-second limit (cybermonklabs/legion#6700). At the
head, in a build Job of 4 arm64 CPUs with `--jobs 4`, the `quint` leg took 195 s and 738
CPU-seconds, its eleven current-head controls among them. With the project pause in every fast
fixture, refusals in accepting before a later
planner alone and the steps under all eight rule combinations, it took 234 s and 914
CPU-seconds: its safety run explored 257,550 states (the two base pushes 89,640 and the steps
64,347 of them) and `told` 30,825. With refusals in every fixture, in an amd64 Job of 8 CPUs, the
safety run had passed 321,266 states unfinished at the 300-second limit. The
`go` leg took 95 s after `models build-go` built its test binaries (140 s from an empty cache);
with an empty cache and no build step its six concurrent test builds alone took 242 to 345 s.

| Instance | Checked by | Scenarios | What its results establish |
| --- | --- | --- | --- |
| `stall_notice_fast` | TLC safety and witnesses, and Quint simulation at CI depth | One issue; all standing owners, `awaiting_person` among them, and both planner positions, with all eight unread/strict/required rule combinations in held and unheld states; the two serial deployment-defined steps, held and unheld, under the required-check rules (an ask) and the no-reason rules (a notice); heads 0..1; separate cases for two base pushes, duplicate base delivery, two in-flight reads, restart, transient rules failure, a session end, backward/forward moves, ask withdrawal and review. Most cases permit one in-flight answer. Only accepting before a later planner (`interrupted`) permits a project pause and one stretch of listener refusals, for `pauseHoldsOutbox`, its fault and `toldInTimeWithoutAcceptance`: an interruption only delays a delivery that a run of any other case can already leave untaken, and no safety property is broken by an interruption itself. | Exhaustive safety and reachable witnesses within the small fixtures; sampled safety over the same fixtures. Duplicate/reordered synchronize deliveries, two active issues, the steps under the other six rule combinations, interruptions in every case and the larger environment bounds remain in deep. |
| `stall_notice_fast_live` | TLC both Told forms, receipt witnesses, negative controls and temporal faults at CI depth | One issue; stable conflicts for every standing owner, `awaiting_person` and the checker's step among them, and both planner positions; readable/non-strict required-check rules. Separate cases permit a replacement head, a session end, an implementing base conflict with a lost event, or a base push that conflicts a clean head in merging. A held reviewing case retains its standing owner. Every case is single-flight. Accepting before a later planner alone (`interrupted`) permits a project pause and resume and one stretch of listener refusals: `told` holds through them there, where the kept merge-forward notice alone tells the architect, and `toldWithoutResume` and `toldWithoutListener` take their counterexamples from it. | Exhaustive liveness for these fixtures, including replacement before or after receipt, not the full rule matrix or combinations of environment moves. |
| `stall_notice_deep` | TLC safety and witnesses at deep depth | The full phase/rule matrix, `awaiting_person` and the deployment-defined steps among them, and separate larger cases: all planner lines; heads 0..2, three base pushes, two active issues on one base, duplicated/late events and reads, rules failure, loss, restart, two session ends, forward/backward moves, ask withdrawal, merger entry, close/reopen and holds. Inactive B is terminal. | Exhaustive safety and reachable witnesses over these finite scenarios, not all combinations of their separately bounded events. The return-to-old-phase case catches the unchanged delivery-fence fault. |
| `stall_notice_deep_live` | TLC current-head Told, receipt witnesses, negative controls and temporal faults at deep depth | Stable conflicts for every standing owner, `awaiting_person` and the checker's step among them, and both planner positions, plus testing with two session ends or heads 0..2, two clean testing issues sharing one base push, and a base push that conflicts a clean head in merging. Each permits a project pause and resume and one stretch of listener refusals. Rules are readable/non-strict with a required check; shared-base, replacement and stable-owner cases are single-flight; the larger head and session cases permit two answers. | Exhaustive liveness for these fixtures, not the full deep rule matrix, multiple base pushes, duplicates, restart, failed rules reads, phase moves or close/reopen. |
| `stall_notice_sim` | Quint simulator at deep depth | Six issues on one base (more than one five-PR batch); bounded phase/rule fixtures or a free scenario admitting 30 base pushes, heads 0..3, two failed rule reads, two crashes and moves back, one restart and close, four issue-hold changes, 99 forward moves. | Sampled safety and required reachable witnesses; it does not prove all orders and is not a state-space reduction. |
| `stall_notice_conformance`, `stall_notice_conformance_sessions` | daemon Go tests | One issue, the nine phases of `allPhases` (no `awaiting_person` and no `step`, Gaps) with all rules, replayable environment actions and listener refusals, on the line with the retro before the merge; a second family ends sessions and starts later launches while a conflict stands. | Code/model correspondence for replayed histories, not an exhaustive proof of Go code. |

Witnesses use a concrete Rust trace first and TLC only on a sampled miss, in the
same module as the exhaustive witness. `clearedAndReturned` follows this path.
A deep witness probe (3,000 runs of 400 steps at seed `0x6565`,
`stall_notice_deep`) did not reach it in 72.757 s of sampling (81.61 s wall).
That is a sampled miss, not a refutation: the matching-module TLC witness check
still follows at deep depth. At ci the 5,000 runs at `0x6565` of these fixtures miss it too,
and TLC reaches it in the head's run in 16.8 s.

The manifest routes CI safety, witness probes and simulation to `stall_notice_fast`
in `stall_notice_fast.qnt`; temporal checks and their faults use
`stall_notice_fast_live` in that file. Deep safety and witness probes use
`stall_notice_deep`, deep simulation uses `stall_notice_sim`, and deep temporal
checks use `stall_notice_deep_live`, all in `stall_notice_checks.qnt`.
The Go replays use `stall_notice_conformance` and `stall_notice_conformance_sessions`
in `stall_notice_conformance.qnt`, whose actions their adapters map.
CI simulation samples 5,000 runs of 80 steps at seed `0x6565`; deep samples 3,000 runs
of 400 steps, with a new seed for each simulator run.
CI TLC uses one worker and a 2 GiB heap; deep uses four workers and a 12 GiB heap.

### Hold faults that the simulator decides

Nineteen planted faults of hold properties name `stage: simulate`, so only the simulator
checks them, at CI and at deep. The deep simulator (`stall_notice_sim`, 3,000 runs of
400 steps, one thread) found each of them under seed `0x6565` and under three random
seeds: 76 of 76 runs. The slowest search took 45.9 s of sampling
(`notice-keyed-on-base-push`, a mean of 345 runs); from its four searches, a run of
3,000 misses it with an estimated probability of about 2 in 10,000, and each other
fault with an estimated probability below 1 in 10^15. The
CI simulator (`stall_notice_fast`, 5,000 runs of 80 steps, seed `0x6565`) finds each of
them. At deep, a simulator miss fails the run: TLC does not check the fault after it.

`mergeable-keeps-the-mark` names no stage. The deep simulator found it under all 16
seeds tried (`0x6565` and 15 random seeds), but after a mean of 571 runs and at most
1,589 runs (up to 104.0 s of sampling), so a run of 3,000 misses it with an estimated
probability of 0.5%. At CI the simulator finds it under the fixed seed and decides it,
as the hold properties' simulation module is TLC's; at deep the simulator's module
(`stall_notice_sim`) is not TLC's (`stall_notice_deep`), so TLC checks the fault in every
deep run, and a sampling miss cannot fail that run.
`no-delivery-fence` stays on TLC at both depths, because the deep simulator missed it
under three of four seeds and the CI simulator misses it under `0x6565`.

### TLC time bounds

Each TLC run has a bound from its measured time: 1.5 times the deep time for the
runs that explore the whole deep state space, and two times the larger of the CI
and deep times for every other run. The `timeout` of a property or a fault applies
at both depths. The deep times are from
[deep run 46523741420](https://github.com/cybermonklabs/legion/actions/runs/46523741420)
at `57d9cf10453f`, and the CI times from
[CI timing run 46561036328](https://github.com/cybermonklabs/legion/actions/runs/46561036328)
at `e6a718d76d73`, both of the draft model.
The deep times of `merger-entry-without-an-ask` and `mergeable-keeps-the-mark` are from
[deep run 46572725918](https://github.com/cybermonklabs/legion/actions/runs/46572725918),
which checked each fault alone with the deep stage's four workers and 12 GiB heap.
The head column is this model's `quint` leg at `ci`, run with `--jobs 4` in a build Job of
4 arm64 CPUs (Neoverse V2), all its checks running side by side: each row's time includes the
entry's transpile where that run made it. Every bound is more than twice the head time. The
deep times of this model, whose deep fixtures keep every interruption and the steps' whole rule
matrix, are not measured yet.

| Run | Deep seconds | CI seconds | Head seconds | Bound |
| --- | ---: | ---: | ---: | ---: |
| Combined safety (`timeouts.hold`) | 2,274.49 | 78.09 | 28.2 (70,754 states) | 57 min |
| `told` | 3,730.36 | 43.22 | 22.0 (12,711 states) | 94 min |
| `restart-forgets-first-read` | 2,258.35 | 67.74 | 33.6 | 57 min |
| `merger-entry-without-an-ask` | 2,087.25 | 66.68 | 31.1 | 53 min |
| `mergeable-keeps-the-mark`, deep only | 92.42 | – | – | 3 min 5 s |
| `clearedAndReturned`, after a sampled miss | 1,408.98 | 61.92 | 16.8 | 47 min |
| `base-push-read-past-implementing` | 87.52 | 38.93 | 17.9 | 3 min |
| `first-head-only-delivery` | 86.57 | 39.03 | 27.8 | 2 min 55 s |
| `weak-clock-starved-by-reads` | 26.24 | 38.82 | 18.2 | 1 min 20 s |
| `no-delivery-fence` | 152.43 | 37.79 | 15.7 | 5 min 5 s |
| `toldDespiteALostEvent` | 25.89 | 43.33 | 4.1 | 1 min 30 s |
| `toldWithoutOutbox`, `toldWithoutSessions`, `toldWithoutResume` | 86.56–86.68 | 38.67–39.39 | 4.2–12.6 | 2 min 55 s |
| `toldWithoutListener` | – | – | 12.0 | 2 min 55 s |
| `toldWithoutHolds`, `toldWithoutConflictNotices` | 150.78–150.79 | 38.81–40.41 | 12.4–12.9 | 5 min 5 s |
| `toldWithoutEvents`, `toldWithoutGitHub`, `toldWithoutReads`, `toldWithoutTicks` | 25.80–26.20 | 19.70–21.25 | 4.3–4.4 | 55 s |
| Each `noReceiptIn*` control other than the two below | 25.74–27.25 | 18.04–20.75 | 1.9–2.6 | 55 s |
| `noReceiptInPlanningFirst` | 28.77 | 19.03 | 2.1 | 1 min |
| `noReceiptInImplementing` | 30.52 | 18.94 | 2.5 | 1 min 5 s |
| `toldCurrentHead`, CI only | – | 35.10 | 8.7 | 1 min 15 s |
| `toldDespiteALostEventCurrentHead`, `toldWithout*CurrentHead`, CI only | – | – | 4.1–9.6 | That of the per-head control of the same premise, 55 s to 5 min 5 s |
| The three `current-head-*` faults, CI only | – | 31.65–32.90 | 18.7–22.9 | 1 min 5 s to 1 min 10 s |
| Another witness after a sampled miss (`timeouts.witness`) | – | – | – | 57 min |

A witness search stops at the first state that shows the witness, so it explores at
most the whole deep space; its bound is that of the whole-space witness search of
`restart-forgets-first-read`. These are command hang guards, not delivery deadlines.
The validator counts each TLC run at its bound against the 350-minute job limit, and each
transpile at the `transpile` bound: 19,730 s of 21,000 s, of which nine transpiles are
1,080 s. A witness that the simulator decides and a fault that names `stage: simulate` have
no TLC run, so that sum does not count them; a sampled witness miss adds its TLC run.

Each entry's transpile to TLA+ (`quint compile --target=tlaplus`) has
`timeouts.transpile: 2m` at ci and at deep, about four times the slowest measured: 15.8 to
28.4 s per entry on GitHub's runners (runs
[46590748250](https://github.com/cybermonklabs/legion/actions/runs/46590748250) and
[46582859485](https://github.com/cybermonklabs/legion/actions/runs/46582859485)), about 21 s
per planted fault on the 4-vCPU ci leg (run
[46646751357](https://github.com/cybermonklabs/legion/actions/runs/46646751357)), and
stall-notice-stalls' ci transpile crossing its 30 s check bound under load (run
[46645826555](https://github.com/cybermonklabs/legion/actions/runs/46645826555)). Without it
the bound would be the stage's `timeout`, 40 minutes at ci and 5 at deep, which at deep puts
the sum over the job limit.

## Go conformance and negative controls

With `LEGION_TEST_PG_DSN` set to a running PostgreSQL database and the pinned Quint
on `PATH`, run the three replays, model controls and README check at CI depth:

```sh
(cd packages/daemon && MODELS_DEPTH=ci GOMAXPROCS=2 go test -count=1 -p 2 \
  -run '^(TestStallNoticeAgreesWithTheModel|TestStallNoticeDeliveryAgreesWithTheModel|TestStallNoticeReadsAgreeWithTheModel|TestStallNoticeModelControls|TestStallNoticeReadmeNamesEveryClaim)$' \
  ./internal/workflow/ ./internal/daemon/)
```

The engine replay rolls back the selected disabled inputs in `stallReplay.probes`
and checks its delivery fences. `TestStallNoticeProbeCatalogueNamesEveryAction`,
also called by the engine replay, reads every action declaration from the model.
`stallProbeCatalogue` names its actual probes, delivery or scheduler checks, or why
it is an environment action or wrapper without a separate engine refusal. An
uncatalogued action fails; an injected action and empty-source control check that
failure path. This is action-scope coverage, not every possible input of each action.

`TestStallNoticeModelControls` is a manifest-driven formal-models test. It runs both
incident scenarios with one expected message deleted. It applies the registered
`notice-mark-removed` patch to a private copy: two reads in one phase must expose a
second queued notice for the delivered head, before a second delivery. It also restores
the obsolete reviewer ask after a forward merge lands after approval;
`aForwardMergeAfterApprovalAsksNoNewReviewTest` must reject that extra row. Each mutated
copy must fail with `QNT508`, not a parse error, type error or timeout. That the
unchanged scenarios and tests pass is the models command's `test` stage's, which runs
`stall_notice_test.qnt`, `cases_on_main.qnt` and `cases_on_merge.qnt` in the same CI leg.
It runs `livenessHeadDomain` with the pinned Quint, at the manifest's ci simulation file,
module and seed with one sample of one step: the unchanged model must not violate it, a
copy whose ci module sets `MAX_HEAD = -1` must, and a copy with the comment-only patch
must not, and a run that does neither (a parse, type or name error) fails the test. It
checks in the manifest that the `restart-forgets-first-read` and
`merger-entry-without-an-ask` faults run at the exhaustive stage against their
ordered-restart and actual-entry witnesses. Each control is a parallel subtest with its
own Quint process and copy. How the models command classifies a checker's verdict is
tested in `tools/models`, not here.

The daemon negative controls run only in private copies, one Go command at a time:

```sh
results=$(mktemp -d)
(
for control in old-policy notice-keyed-on-base conflict-defers-false notice-dropped-without-a-session; do
  go -C tools run ./stallcontrols "$control" --output "$results/$control" || exit 1
done
)
```

`old-policy` restores the conflict and base-read rules of `824cea7ea76f` on the
current storage/API and runs all three replays. The other controls each plant one
fault and run the replay that reads it: `notice-keyed-on-base` keys the notice's mark on
the base push and `conflict-defers-false` makes `classify.ConflictDefersForRound` answer
false, each read by the engine replay; `notice-dropped-without-a-session` ends a conflict
notice that reached no live session, read by the delivery replay. Each verdict records the
command, source/daemon/policy heads, elapsed time, mutation patch and full Go JSON output.
A caught fault requires a failing named test and a numbered model state: a build error, missing
prerequisite, timeout or passing mutant is not a caught fault. `old-main` instead
copies the literal historical daemon tree; if the current replay requires APIs
absent there, its result is `NORESULT`, not evidence that a rule was caught.

## Gaps

The model's abstractions and scope limits:

- How GitHub computes a conflict, and what CI concludes: the environment chooses both freely, so every answer the code can get is in the model.
- The base's batch reads five pull requests to a GraphQL query (`baseReadChunk`), splits a query that times out, and is paced by the installation's gate (`queryGate`). The model reads each owed pull request on its own; the read scheduler's Go test holds the batch to the reads the model owes.
- The ladder's count of five reads and its follow waits of one to ten minutes are one owed `LADDER` read that repeats while GitHub answers `unknown`. Only the order of reads and answers decides a claim, not their spacing; the wait that does decide one, the minute between two CONFLICTING reads, is `tick`.
- An answer is applied before the next tick. A read made in one 30-second window is never compared with a first read across a tick it did not see.
- One base branch, compared by name, as the code compares it (`ConflictRead.Base`). A pull request whose base changes is out of scope.
- The review round (`reviewRound`, `classify.MergeOutcomeOf`): a reviewer's approval and its round are the environment's `advance` out of reviewing, which the model allows only where the round can end (`classify.RoundWaitsOnMergeState`: a MERGEABLE answer at the head, or a confirmed conflict). The technical review recorded with no decision, which the conflict rules read, is `review`.
- A close before the daemon recorded the pull request (`workflow.closed` finds no record): the environment closes only a recorded pull request.
- The architect's `pr-closed-unmerged` notice on a close: a stall cause of the third pull request (R4), not a conflict.
- A tree that lingers (`record.TreeLingers`) asks and tells nothing; the model has no tree.
- A new issue generation: the model follows one generation, so its head/notice history is not reused by another generation.
- Issue holds keep the standing phase in `rec.phase` and the hold in `rec.held`; `holdWith` changes the hold and spends one bounded `holds` action. A held issue cannot complete a worker step. Task stops may hold `admitted`; `awaiting_children` and `awaiting_person` cannot be held, even in initial states. Planner steps, `awaiting_children`, `awaiting_person` and `step` are explicit fixture cases, not omitted phases.
- A parent held for its children stands at retro (`record.StandsAt`, `record.HeldForChildren`), so it reads its base push as a ladder, not as merging's one read. The model has no child issue, and its hold is the plain hold of `record.StandsAt`'s other cases.
- A deployment-defined step is two serial roles after the implementer, `checker` and then `linter`. The daemon stands both in phase `step` and tells them apart by the running step's role (`record.Issue.WorkerAt`, `conflictStepLeft`); the model names the linter's place `step:linter`, so the notice's phase field carries that role. Other step layouts (a step before the implementer, more than two steps) are not fixtures.
- The engine, delivery and read replays run the conformance instances, whose phases are the draft's nine: they seed no `awaiting_person` and no `step`. The step fence is held to the code by `TestAConflictNoticeAtStepFollowsTheRunningStepsRole` and `TestAConflictNoticeAtStepWhoseAddresseeStaysDeliversNothingOnceItsStepEnds` in `internal/workflow`, not by a replay of the model.
- A run whose retro runs beside the merge (`record.RunRetro.RetroBesideMerge`, the line of a run that starts on `main` now) moves from accepting into merging, whose owner is the merger, and in accepting the merge comes next (`classify.MergeComesNext`, the model's `mergeComesNext`). The engine replay's hand-written run `acceptanceBesideTheRetroMovesIntoMerging` walks that line: a conflict confirmed in accepting tells the architect and asks nobody, and the sign-off moves the issue into merging, whose merger is asked. The TLC fixtures and the conformance instances put the retro before the merge, the line a run recorded before the retro moved beside the merge keeps, and their claims are not checked on the shorter line.
- The listener refuses for one stretch of a behaviour (`env.refusalUsed`) and the project pauses once (`env.pauseUsed`), and only in the scenarios the instance's `INTERRUPTIONS` names: every scenario at deep and in the Go conformance instances, and at ci accepting before a later planner. An architect notice other than a merge forward's that the holder did not confirm is kept as one row; the daemon sends at most three copies (`noticeReholdDelays`) and then finishes it undelivered, the same end the model reaches when the holder refuses the delivery mode or the grant denies the forward. A merge forward's notice is retried instead, while its conflict is owed. An earlier listener's report of a forward it could not complete (`reholdNotice` from `noticeExceptionSubjects`) re-holds a copy of any architect notice at most three times; the model states the current listener, whose answer to the publish `noticeAnswered` reads.
- Head and base events can be delayed, duplicated and reordered. The head comparison drops stale head events. `baseMoved` suppresses a repeated identical base commit, not a different base commit delivered late.
- Conflict-role notices, merge-forward's head-bearing architect notices, asks and holds are delivered in every checking module because each can tell an owner about a conflict. Other undecided-review notices, landed and withdrawal rows are retained for full-row Go conformance; they do not establish `told`. A fresh landing queues no review row; the engine's delivery-guard probes also check the code's draining rule for an already-queued `MergeForwardReview`.

## Interface for a system model

For the system model of dispatch://INFRA-6532:

- Consumes: GitHub's events of a pull request and of its base (late, twice or lost), GitHub's answers to reads (`unknown` until computed), the base's rules (unreadable), the issue's phase moves, and each role's session.
- Emits: a conflict notice to the owner of a phase, a merge-forward ask to the implementer or the merger, holds, the withdrawal and landed messages, and the architect's checks-red notice.
- Shares with the plan-workflow model (dispatch://INFRA-6542): the issue, its phase, the phase's owner and a worker's completion. Shares with the merge-window model (dispatch://INFRA-6540): the pull request, its head, the base and the conflict relation a push changes.
- Projection to system state: the record's `ConflictingHead`, `ConflictRead`, `MergeForward` and the notice's marks are the daemon's; GitHub's head and `mergeable` are the world's.
