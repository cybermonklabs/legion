# The issue pod

This model states the issue-pod part of INFRA-6266, spec v11 and plan v48.
It changes no production Go.
The permanent replay, `TestIssuePodModelAgreesWithTheCode`, belongs to p11, after the production parts that make the target protocol true.
The historical replay draft and its trace modules are evidence outside the change.

## Files and entry points

| File | Purpose |
| --- | --- |
| `policy.qnt` | The disruption table, target-bound permit check, complete idle/left/unowned decision functions, capacity predicate and launch pod-decision branches. |
| `protocol.qnt` | Two role views, pod identity, durable stop/round records, heartbeat and connection state, service settings, content digests, transitions and independent before/after monitors. |
| `pod.qnt` | Search entry, 38 holds and 40 witnesses. |
| `ci.qnt` | Explicit exports at three successive issue-pod incarnations, two rounds over one pod, and 12 events. |
| `deep.qnt` | Eight pod incarnations, four rounds over one pod, and 64 events. |
| `scenarios.qnt` | Unrestricted row zero and 64 reproducible input sequences. |
| `tests.qnt` | Named sequence regressions, every stop kind over the nine required views, source-branch tables, and disabled/no-op regressions. |
| `faults/*.patch` | 52 decision mutations and one Go negative control. |

`init` gives the unrestricted row at least half of the samples.
That row chooses from every enabled event, including changes to each idle-view flag; it is not a scripts-only exhaustive search.
A finished sequence stutters.
The horizon bounds inputs, not the duration represented by a timer event.
Simulation and exhaustive checking use the same effective entry at each depth, so a reaching simulation can settle a witness or fault for that depth.
There is no fault-only module and no stage or depth exclusion of a property.

## State and abstraction boundaries

Times are integer seconds.
`-1` is an absent time, distinct from time zero.
The events that advance time use the real policy intervals: 1 s, 10 s, 299 s, 300 s, 600 s, 1,800 s, 10,800 s and 21,600 s.
The exact 120/121-second capacity boundary is also tested directly.
Pause-held time is added to a round's end and excluded from its accumulated wait for room.
A stop's first ask and a pod's first room hold survive a daemon restart; the permit does not.
The clock saturates at 64,801 seconds; the three-hour room age saturates at its decision threshold.
Counters used only to distinguish none/once/repeated are capped.

Roles 1 and 2 stand for distinct claim tokens and saved sessions.
Their order is retained by the idle decisions, just as the Go view retains claim order.
Each role has a generation, process/turn state, turn/report times, report generation, reported kinds, pending-task state, round identity, ask/answer/head and left-round mark.
A report from an older launch or an older activity timestamp is a no-op.
The explicit `no-report` input supplies an absent observation; it is not a production operation that deletes an existing activity report.
A later turn can make a previously settled report stale without changing that report.

`pod` is an incarnation identity, not a Kubernetes pod name.
A completed teardown advances the identity to that of the replacement; it does not assert that a replacement is already scheduled.
The daemon replay compares teardown calls and stored decisions, while the Sandbox replay compares real tracked UIDs at actual launches.
A fake runtime call is evidence of daemon intent, not of Kubernetes deletion or service survival.
The record of a teardown remains available when suspension landed but the call failed, so a restart can finish the recorded act.

Boundary results are inputs: disk cleanliness or a failed read, authorization/read failures, Kubernetes ownership and binding facts, drift classifications, and external diagnostic facts.
They are not adapter-owned decisions.
The diagnostic record preserves the pod, last answer time, each condition and its time, container restart counts and last states with their times, node, CPU and memory points or metrics error, and both exec results.
The monitor compares the whole record, not a nonempty flag or a count of fields.
The same record is retained in the notice if posting its comment fails.
`diagnosticValuesAreCopiedRatherThanFilledWithConstantsTest` changes the external values and checks that the record changes with them.

## Decisions and source correspondence

Paths in this table are under `packages/daemon/internal/`.
The source was read in the model workspace at base `f1e978e1625f917ffdb0c94f5a1860cdfb1f552d`.
The historical replay separately overlays the model and runner on `5dd96109c02aa298ac93eeeeada36be58cadc953`.

| Model decision | Source and read/write boundary |
| --- | --- |
| `disruption`, `accepts` | Target `workflow.Disruption`, `StopKind`, `PodView`, `runtime.Permit` from p10a. Reads kind, role turns/reports, disk, room, bounds and holds; returns allow/hold/read, recipient, bound and reason. Only an allowing decision creates the permit used by a physical stop. Zero and wrong-target permits are refused. |
| `idleRelease`, `leftStops`, `leftClose`, `leftAfterCheck`, `noRoleDiskHold`, `unownedRelease` | `workflow/idle.go` `IdleRelease`, `leftPodStops`, `LeftPodClose`, `LeftPodCloseAfterCheck`, `NoRoleDiskHold`, `UnownedPodRelease`. Refusal order, quiet/decline precedence, live-role order, turn fences and kept-volume read exemption are retained. Workflow standing and phase-owed predicates are inputs owned by workflow/claim protocols, not reimplemented here. |
| `work`, `reported`, `newestRunning` | `claim.ReadSessionWork`, `store.PutClaimActivity`/`ClaimActivity`, `daemon.backgroundClaims`. Idle/round reads require a current-launch report at or after the turn; pause/leave/refresh/launch read the newest current-launch report regardless of age. |
| `waitsForRoom` | Capacity part of `sandbox.(*Runtime).stuck` (`probe.go:653-679`), not the broader old `observe.verdict` condition. Includes project ownership, Pending, False/Unschedulable, creation-time fallback, strict boot-timeout comparison, and all three exclusions. |
| `sweep`, `openRound`, `endRound`, `clearRound` | `daemon.reconcileIssuePodUpdate`, `readRoundEnd`, `readReplacement`, `roundClock.roundBound`, `replacementDue`, `issueReplacementDue`, `roundPodEndsAtLaunch`; `supervise.openPodUpdate`, `podUpdateSignalled`, `leaveRound`, `clearUpdate`. Adds p6's recorded end and p10b's room withdrawal/ordinal. Represents no owner, split/held pod, unread/gone pod, boot draining round, opening limits, dirty/unread disk, breaking drift, failed record, refused call, and an act that landed before its call failed. |
| `askStop`, `decideStop` | `daemon.pauseStop`, durable `store.PauseStop.AskedAt`, `supervise` suspension entry points. A restart does not reset the work bound. Failed/retired, already suspended and queued/no-process rows end without another physical stop. The turn-end report gets a 10-second window. |
| `launchDecision`, `launch` | Pod-decision branches of `sandbox.relaunch` and `launcherBound`: nonlive/stuck pod, superseded/reset disk, fixed facet, covered/uncovered drift, installing-plugin image rule, missing role/slot, binding error versus invalid binding, finished round, unread template, reviewer floor, moved session store, missing credential, invalid resume. Adds the before-hello adoption rule and the sibling-work gate. |
| `diagnose`, `replaceHung` | Target p9 heartbeat/hung path. The existing `sandbox.verdict` is the baseline observation path. First recovery keeps sessions; a second hang of the same issue strictly inside six hours records/deletes again and suspends every role. |
| worker-hello transition | `stream.Listener.register`, with p9's higher-generation displacement and Closed-before-Hello order. Same-generation duplicates remain refused. |
| service transitions | `launcher.Run`, `testPGEnv`, `serveTestPG`, and p3's launcher-owned NATS, ten-second restart, address/monitor/lock environment and exclusive test-binary lock. A role generation change leaves both service identities alone. |
| drift-sweep transition | `sandbox.podShapeDrift`/`PodDrift` plus p6's per-mounted-key digest input. ConfigMap and Secret reasons contain object/key identifiers, never content. Content alone drains; it opens no round. |
| completion transition | `api.answerCompletion`/`staleClaim` and INFRA-3642 R3: stale contract is checked before body decoding, including during a turn, except an open round; an unknown current-contract field remains 400. |

The launch's existing `launchTaken` workspace read records replacement loss.
It is not authorization and does not hold a replacement for sibling work.
The existing `TestAPodTheControllerRecreatedIsBoundAtItsLaunchersHello` already keeps a controller-remade pod **after** hello rebinds the Secrets.
The target's remaining adoption case is a launch **before** that hello, with Secrets still naming a vanished older pod.
Neither fact is reported as a newly discovered baseline failure here.

## Every R6 row

| Stop kind | What holds it | Bound and action |
| --- | --- | --- |
| Idle release | Turn, running or absent/stale report, dirty/unread workspace, and the existing idle-view refusals | No bound; keep it. Read the disk before any role stops. |
| Update round | Unanswered ask, turn, running or absent/stale report; persistent owner/pause holds; room wait | At the recorded grace, ordinary work holds end but disk and owner/pause rules remain. A room wait suppresses opening or withdraws an ended round until the three-hour active-time bound. |
| Pause stop | Turn; newest current-launch report naming subagent or background job | At the next turn's end or ten minutes after first ask. A turn still running at ten minutes is not cut. No disk read; record the pause and owe a launch when the bound stops it. |
| Leave, backlog move, linger, hand-over, stopped task | Turn and newest running work | Ten minutes, with the pause row's running-turn exception; stop without disk read and tell the architect. |
| Suspension between production-check looks | Turn and newest running work | Its ten-minute row; no disk read. Unlike pause/leave, this row states no exception that extends a running turn past the bound. |
| Idle stale-plugin refresh | Turn and newest running work | No bound and no relaunch while held. |
| Launch-owned pod/Sandbox/volume replacement | Another role's turn or newest running work; ready remade pod is kept | At thirty minutes tell the architect once, continue waiting, charge nothing, run no registration deadline. |
| Boot orphan | Dirty/unread disk, in addition to the caller's ownership fences | No bound; keep it. |
| Hung pod | Nothing | Diagnose, record, permit and grace-zero replacement without disk read. |
| Direct operator/controller stop, suspend, fresh session | Nothing | As asked, but still through permit construction. |
| Claim's own failure | Nothing | Existing failure result, but still through permit construction. |

The caller does not select a more permissive row by being the controller.
A controller pause uses `pause`; a controller backlog move uses `leave`.
`everyStopKindOverEveryRequiredViewTest` gives all eleven kinds all nine c-gate-table views, including old running reports, no report, unread disk, room and the otherwise idle view of a hung pod.

## Requirement map

| Requirement at its approved version | Statement, actions and properties, or explicit boundary |
| --- | --- |
| R6 gate, permit, kind rather than caller | All rows above; `noVoluntaryStopWithoutThePermit`, `eachStopFollowsItsRow`. Constructor visibility and the inventory of Go methods/callers are p10a's type-checking tests, not a claim about Quint access control. |
| R6 newest activity, disk, replacement room | `work`, `newestRunning`, `waitsForRoom`, disk decision and source-ordered idle functions; `roundsReadWorkAndKeepDirtyDisks`, `aNewTurnVoidsTheWorkspaceRead`. |
| R6 decision log and ended process | `recordDecision`, target/generation in the ended record; `everyGateDecisionAndStopIsRecorded`. Exact Go log rendering and the fleet sweep's aggregate issue list are p10a/p10b renderer tests. |
| R7 pod binding, gate, launcher-owned test services | Launch/service properties below. Claim start/resume/fresh-session selection and failure charging are owned by m-claim. Pod replacement and second-hang suspension preserve the sessions at that boundary. |
| INFRA-5558 v3 R1, all holds and end cases | Subagent and async-job; current-launch old report; no report/settled report; report after turn end; next turn end; ten-minute bound without cutting a turn; durable first ask; resume cancellation; owed launch. `pauseStopHeldByRunningWork`, `pauseStopAtItsBound`, `aStopKeepsItsFirstAsk`, `resumeCancelsAHeldPauseStop`. |
| INFRA-5558 R2 | `pauseCauseNamesItsPause`; source remains released; an idle release is not restamped as a pause. Exact sentence wording is p10b's supervise renderer test. |
| INFRA-5558 R3 | Named `pause*Test`, `lateEndReportHoldsTheStopTest`, `restartKeepsPauseFirstAskTest`, `resumeDropsPauseStopTest`, and pure report tests. |
| INFRA-5296 v4 R1 | Own-project capacity predicate, all three exclusions, timeout boundary; opening spends neither limit while room holds. `noRoundOpensWhileAPodWaitsForRoom`, `roomHoldsAreDurableUnchargedAndExcludePause`. Plugin refresh is a separate row, not held by room. |
| INFRA-5296 R2 | Sweep and launch ending paths withdraw without ending pod; clear round/ask/answer/head, send held task when idle or at turn end, new ordinal, reject old answer/ask/end. `aRoundAtItsEndIsWithdrawnWhileAPodWaits`, `aWithdrawnRoundCannotAffectTheNext`, `aRoundsEndSendsItsHeldTask`. Withdrawal prompt prose is p10b's renderer check. |
| INFRA-5296 R3 | First hold is durable, combines opening and withdrawal holds, excludes pause time and ends at three hours. `theWaitForRoomEndsAtThreeHours`, room durability hold. |
| INFRA-5296 R4 | One hold/withdraw sweep log and a bound mark; the record supplies round/drift/first hold. Aggregate multi-issue log formatting and the wait count are Go's sweep renderer, outside this one-issue protocol; p10b `TestTheWaitForRoomIsLoggedOncePerSweepAndAtItsBound`. No setting or API contract is added here. |
| INFRA-5296 R5 | Named room tests, both ending paths, fresh round and all late-event regressions; direct capacity exclusions table. The historical replay's unavailable project-capacity interface is listed below, not counted as a pass. |
| INFRA-3509 v2 R1 and Acceptance | `aLaunchKeepsTheReadyPodItsSandboxMade`; before- and after-hello cases are distinct. Legitimate replacement retains its reason and old/new incarnation identity. Exact one-line log fields remain p11's `TestALaunchThatReplacesAPodLogsWhy`. |
| INFRA-4021 v13 R1 | Connected silence and disconnect reach 300 seconds; a long answering turn does not. `aHungPodIsReplacedAfterFiveMinutes`. |
| INFRA-4021 R2 | Full diagnostic record, unavailable metrics, failed comment fallback, no disk read, grace zero, both recipients once per replacement, sessions kept, second hang suspends and relaunches none. `aHangRecordsWhatItDestroys`, `aSecondHangSuspends`, `hungRecoveryKeepsEachSession`. |
| INFRA-4021 R3 | Roles-only liveness probe, timeout 20 s, period 60 s, failure threshold 3: manifest construction, not an event decision. Explicit model/replay gap; p9 `TestTheRolesContainerDeclaresALivenessProbe` and the live proof hold it. No pod manifest is changed by this model part. |
| INFRA-4021 R4 | A detected hung pod's process reads gone; after replacement sessions remain available to m-claim's recovery. The baseline Probe replay reaches the observation difference; fresh-session HTTP acceptance is p9/p11's API rig, not a Sandbox-private helper call from daemon. |
| INFRA-4021 R5 | Higher-generation hello closes old socket and queues Closed before Hello; duplicate generation refused. `aNewerHelloClosesBeforeItBinds`, `aSameGenerationHelloIsRefused`. Refusal peer/token/bound-peer log fields are checked by the draft stream replay. |
| INFRA-1563 v2 Acceptance 1 | Launcher service restart/address/environment and ten-second NATS bound. `testNATSRestartsWithinTenSeconds`, `testServiceEnvironmentNamesItsLauncher`. No NATS supervisor API exists in the historical baseline. |
| INFRA-1563 Acceptance 2 | `testServicesOutliveARolesReplacement`; pod launcher identity is independent of role generation. The actual same-server live lifetime proof is p11 c-gate-live (4), not the environment-only launcher rig. |
| INFRA-1563 Acceptance 3 | Worker skill text naming the server/address is owned text in the final production part, deliberately unchanged by this model part. It is not executable protocol state. |
| INFRA-1563 p3 integration | One exclusive test-binary lock, service-owned environment, setting off removes inherited addresses. `testBinariesTakeTurnsOnOneServer`, environment hold. Binary/image build and memory-guard protection are p3's launcher/image tests. |
| INFRA-3642 v6 R1 | Fixed end recorded at opening; shorter/longer setting cannot move it; legacy round restatement keeps current-grace behavior until close. `aRoundEndsAtTheEndItsAskNamed`, `legacyRoundsKeepTodaysGraceReading`. |
| INFRA-3642 R2 | Ask reads the same end; API `read_record`/state rendering of new columns is p6's contract-band test, an explicit rendering gap rather than an inferred pass. |
| INFRA-3642 R-fold | Pending task is released immediately to an idle live claim or after its turn. A worker holding no task gets no invented task; silent phase-worker repair belongs to workflow/m-claim. `aRoundsEndSendsItsHeldTask`. |
| INFRA-3642 R3 | Old-contract completion before decoding, during turn too; open-round exception; current unknown field remains 400. `aStaleCompletionIsRefusedBeforeItsBody`. The API draft reuses `newHandoffHarness`, `newLiveClaim` and a real authenticated grant, restores a persisted old contract, and posts the unknown-field body to the real completion decoder. |
| INFRA-3837 v2 R1 as R8 changes it | ConfigMap/Secret mounted key digest difference is **draining**, never round-opening, with object/key reason and no content. `aChangedKeyIsDrift`, `contentDriftDrainsWithoutOpeningARound`. |
| INFRA-3837 R2 | No annotation invents no digest and no drift. `legacyPodWithoutDigestsDoesNotDriftTest`; changed-key hold checks the only-if direction too. |
| INFRA-3837 R3 | One object read per sweep rather than per pod; comparison uses digest values. Distinct object reads are explicit in `keys.reads`/`readCalls`; `digest-per-pod` is caught. Hash algorithm/serialization and Kubernetes API transport are Go boundary tests, not cryptography modelled in Quint. |
| R9 | Every manifest hold has a witness and a decision fault below. Named branch regressions and the minimum-size table are included. Exhaustive proof, independent reading and historical behavior results are not asserted without their runs. |

## Holds, witnesses and faults

The first thirteen rows are plan v48's required first properties.
A witness names a reachable protocol state, not a monitor verdict.
A fault changes only `FAULT` in `policy.qnt`; it never edits a monitor.
The script numbers refer to `SCRIPTS` in `scenarios.qnt`, with row zero unrestricted.
These are authored reaching paths; reaching/fault verdicts remain unverified until the check batch runs.

| Hold | Witness (script) | Planted fault(s) |
| --- | --- | --- |
| `noVoluntaryStopWithoutThePermit` | `aPermittedStopRuns` (15) | `permit-bypass` |
| `eachStopFollowsItsRow` | `aDirectStopIgnoresRunningWork` (15) | `hold-direct-stop` |
| `pauseStopHeldByRunningWork` | `aPauseWaitsForASubagent`, `aPauseWaitsForABackgroundJob` (4,5) | `ignore-background`, `cut-turn` |
| `pauseStopAtItsBound` | `aPauseBoundOwesALaunch`, `theNextTurnEndsAPauseWait` (6,7) | `lose-pause-launch` |
| `noRoundOpensWhileAPodWaitsForRoom` | `roomPreventsAnOpening` (19) | `ignore-room-open` |
| `aRoundAtItsEndIsWithdrawnWhileAPodWaits` | `roomWithdrawsARound` (20,22) | `ignore-room-end` |
| `theWaitForRoomEndsAtThreeHours` | `roomBoundAllowsAnOpening` (23) | `room-forever` |
| `aLaunchKeepsTheReadyPodItsSandboxMade` | `aRemadePodIsKeptBeforeHello` (34) | `replace-remade` |
| `aHungPodIsReplacedAfterFiveMinutes` | `aHungPodIsReplaced` (39,40) | `hung-early` |
| `aSecondHangSuspends` | `aSecondHangSuspendsEveryRole` (42) | `second-hang-relaunch` |
| `testServicesOutliveARolesReplacement` | `bothTestServicesSurviveARole` (48) | `service-owned-by-role` |
| `aRoundEndsAtTheEndItsAskNamed` | `aShorterGraceKeepsTheNamedEnd` (25) | `moving-round-end`, `wrong-ask-end` |
| `aChangedKeyIsDrift` | `aChangedMountedKeyDrifts` (52) | `ignore-key`, `drift-no-annotation` |
| `pauseCauseNamesItsPause` | `aPausedProcessNamesPauseThree` (6) | `pause-cause` |
| `aStopKeepsItsFirstAsk` | `aRestartKeepsTheStopAsk` (10) | `restart-stop-age` |
| `resumeCancelsAHeldPauseStop` | `aResumeDropsTheStop` (11) | `resume-keeps-stop` |
| `requestedStopsReadNoDisk` | `aLeaveStopsWithoutADiskRead` (12) | `stop-reads-disk` |
| `roomHoldsAreDurableUnchargedAndExcludePause` | `aPauseExcludesRoomTime`, `roomBoundAllowsAnOpening` (24,23) | `charge-room-hold`, `restart-room-age`, `count-paused-room` |
| `aWithdrawnRoundCannotAffectTheNext` | `aFreshRoundIgnoresOldMessages` (21) | `reuse-round-id`, `old-answer-counts`, `old-ask-publishes`, `old-end-clears` |
| `aRoundsEndSendsItsHeldTask` | `aWithdrawnRoundsTaskIsSent` (20,27) | `lose-held-task` |
| `legacyRoundsKeepTodaysGraceReading` | `aLegacyRoundReadsTheNewGrace` (26) | `freeze-legacy` |
| `roundsReadWorkAndKeepDirtyDisks` | `aDirtyRoundDiskIsKept` (29) | `idle-silence`, `ignore-dirty-disk` |
| `aNewTurnVoidsTheWorkspaceRead` | `aTurnAfterTheReadKeepsThePod` (31) | `ignore-new-turn` |
| `aReplacementIsRecordedBeforeItActs` | `aRecordedSuspensionFinishesAfterRestart` (33) | `ignore-record-refusal` |
| `aLaunchWaitsUnchargedForItsSibling` | `aSiblingHoldsALaunch` (37) | `launch-over-sibling`, `charge-held-launch`, `held-deadline` |
| `aHeldLaunchTellsOnceAtThirtyMinutes` | `aLaunchTellsOnceAfterThirtyMinutes` (37) | `repeat-launch-notice` |
| `aFailedBindingReadLeavesThePod` | `aBindingReadErrorKeepsThePod` (36) | `binding-error-is-success` |
| `aHangRecordsWhatItDestroys` | `aFailedCommentKeepsTheDiagnosticRecord` (44) | `missing-hang-record`, `hung-delete-grace` |
| `hungRecoveryKeepsEachSession` | `aHungReplacementKeepsBothSessions` (39,42) | `hung-forgets-session` |
| `aNewerHelloClosesBeforeItBinds` | `aNewHelloDisplacesTheOldConnection` (46) | `reject-new-hello`, `hello-before-close` |
| `aSameGenerationHelloIsRefused` | `aDuplicateHelloIsRefused` (47) | `same-hello-binds` |
| `testNATSRestartsWithinTenSeconds` | `aKilledNATSIsServingAgain` (49) | `nats-no-restart` |
| `testBinariesTakeTurnsOnOneServer` | `aSecondBinaryWaitsForTheLock` (50) | `lock-clobber` |
| `testServiceEnvironmentNamesItsLauncher` | `aLauncherGivesItsServiceAddresses` (48) | `service-env` |
| `contentDriftDrainsWithoutOpeningARound` | `changedKeysOpenNoRoundAndCostOneReadEach` (52) | `digest-per-pod`, `content-opens-round` |
| `aStaleCompletionIsRefusedBeforeItsBody` | `anOldContractBodyIsStale` (56) | `decode-stale-first` |
| `everyGateDecisionAndStopIsRecorded` | `aDecisionHasItsLogAndEndedProcess` (15) | `unlogged-decision` |
| `idlePolicyKeepsItsRefusals` | `aMissingPodIsNotReleased` (59) | `idle-no-pod` |

`code-silence-is-settled.patch` changes Go's `claim.ReadSessionWork` to treat absent or stale reports as settled.
The draft's `old_report` round case must then request a replacement where the model holds it.
It is not a manifest fault until p11 commits the permanent Go replay, so this model-only manifest does not refer to an absent Go test.

## Minimum sizes and disabled branches

These are hand-derived input paths, not state-enumeration results.
`B` means `breaking-drift,sweep`; `P` means `pause,ask-pause`; `H` means `five-minutes,detect-hang,diagnose,replace-hung`.
A time advance is one input whatever the seconds it advances.
Two role slots are needed only for a sibling hold or for all-role recovery; one suffices for a local stop.
One additional project pod supplies a wait for room.

| Case | Short path | Events | Other minimum |
| --- | --- | ---: | --- |
| Zero/wrong permit | `zero-permit` / `wrong-permit` | 1 | 1 role, 1 pod |
| Idle missing report; dirty/unread orphan | `no-report,idle`; `dirty-disk,orphan` | 2 | 1 role/pod |
| Pause subagent/background hold | `running,P,decide-stop` (or background-job) | 4 | 1 role/pod |
| Pause bound and owed resume | `running,P,ten-minutes,decide-stop,resume` | 6 | 1 role/pod |
| Ask in a turn; report after its end; next turn and its own later report | Script 7, two end/report windows | 12 | 1 role, 2 turns |
| Pause no-report/settled compatibility | `P,decide-stop` after appropriate input | 3–4 | 1 role/pod |
| Stop ask survives restart | `running,P,five-minutes,restart` | 5 | 1 role/pod |
| Resume cancels held stop | `running,P,resume` | 4 | 1 role/pod |
| Leave at bound and architect notice | `ask-leave,ten-minutes,decide-stop` | 3 | 1 role/pod |
| Look's bound over a turn | `turn,ask-look,ten-minutes,decide-stop` | 4 | 1 role/pod |
| Refresh work hold; direct/own failure over turn | `running,refresh`; `turn,direct` | 2 | 1 role/pod |
| Room suppresses opening | `breaking-drift,room-on,sweep` | 3 | 2 project pods |
| Room withdraws at grace, sweep or launch | `B,room-on,half-hour,sweep/end-round` | 5 | 2 project pods |
| Withdrawal sends pending task | Insert held-task in preceding path | 6 | 1 task |
| Withdrawal during task's turn, send at its end | Script 27 | 8 | 1 task/turn |
| Fresh ordinal and all three late inputs | Script 21 | 10 | 2 rounds on same pod |
| Three-hour room bound | `breaking-drift,room-on,sweep,three-hours,sweep` | 5 | 2 project pods |
| Room bound excludes pause and survives restart | Script 24 | 10 | 1 pause/restart |
| Fixed end/ask survives shorter grace | `B,ask-round,short-grace,sweep` | 5 | 1 round |
| Legacy restatement keeps current grace | `breaking-drift,legacy-round,short-grace,sweep` | 4 | 1 legacy round |
| Strict round work hold; grace overrides | `B,answer,peer-answer,running,sweep`; then half-hour,sweep | 6;8 | 2 roles |
| Dirty nonbreaking disk kept; breaking disk taken | `waiting/breaking-drift,sweep,dirty-disk,half-hour,sweep` | 5 | 1 round |
| New turn after workspace read | Script 31 | 7 | 1 prepared read/turn |
| Record refuses teardown | `unread-record,orphan` | 2 | 1 pod |
| Act lands before failure, restart finishes it | Script 33 | 8 | 2 pod identities |
| Remade pod before/after hello | `remake-pod,launch`; insert hello-rebind | 2;3 | 2 pod identities |
| Failed Secret read keeps pod | `binding-error,launch` | 2 | 1 pod |
| Sibling holds launch; thirty-minute notice once | `bad-binding,peer-running,launch,half-hour,launch,launch` | 6 | 2 roles |
| Missing slot waits | `missing-slot,launch` | 2 | 1 pod |
| Five-minute detection/replacement | `H` | 4 | 2 pod identities |
| Just before/exactly at five minutes | Script 39 | 6 | 299/300 s |
| Disconnect; answering long turn | Script 40; script 41 | 5;4 | 1 launcher |
| Second hang inside/outside six hours | `H,H`; `H,six-hours,H` | 8;9 | 3 pod identities, 2 roles |
| Missing metrics and failed comment fallback | `metrics-absent,comment-refused,H` | 6 | 1 diagnostic record |
| Delete refusal then successful retry | Script 45 | 7 | 1 retained record |
| Higher/same-generation hello | `new-generation,worker-hello`; `worker-hello` | 2;1 | 2 generations/1 |
| Service survives role; service restart | `services-on,role-replace`; `services-on,nats-dies,ten-seconds` | 2;3 | 2 role generations/1 |
| Two binaries share one lock | `lock-first,lock-second` | 2 | 2 binaries, 1 server |
| Enabled/disabled service environment | services-on / services-off | 1 | 1 launcher |
| Changed/unchanged key | `change-key,drift-sweep`; `same-key,drift-sweep` | 2 | ConfigMap + Secret |
| Missing digest/refused read | Script 54 / 55 | 3 | 1 old pod |
| Stale body in turn; current unknown; round exception | Scripts 56 / 57 / 58 | 4 / 2 / 4 | 1 contract pair |
| Complete idle/left/unowned and launch branch tables | Direct named tests over values | 0 | No scheduler event needed |

The largest explicit required reaching history is 12 events, with three successive pod identities and two rounds over one pod.
Those are `ci`'s bounds.
The deeper profile increases each bound and runs the same protocol.
No CI or TLC duration has been measured by this change; the five-minute limit is recorded, not claimed to have passed.
R9's minimum sizes take precedence if the off-pod exhaustive measurement exceeds that limit.

Named tests hand-trace no-op and disabled branches rather than relying on random simulation:
`disabledAndNoopBranchesKeepEveryHoldTest`, `duplicateAskKeepsFirstTimestampTest`, `splitUnreadGoneAndDrainingBranchesTest`, `stoppedAndRetiredClaimsEndTheirPauseRowsWithoutAnotherStopTest`, `noOwnerAndExhaustedLimitsOpenNothingTest`, and `oldGenerationAndOlderActivityReportsAreNoopsTest`.
The direct idle/left/unowned tables cover refusal precedence, no live claim, no process, queued close, pause hold, kept disk, failed read, decline, quiet period, reminder and a later turn.
The launch table covers each replacement origin, each wait/refusal and the installing-plugin exception.
Each sequence asserts the complete accumulated monitor set is empty.
These tests have been authored but have not yet been run as part of the final batch.

## Findings at 5dd96109

No historical behavioral verdict is asserted before the replay command runs.
The draft is outside the change at `m-pod-evidence/` in the batch's scratch evidence directory.
`replay-baseline.sh` archives the exact baseline, overlays only the common brief's runner/model paths plus draft tests and extraction helpers, and runs the draft by name.
It neither replaces production Go nor imports any session store or transcript.
No evidence branch or commit has been published by this change.

The reused rigs are U (`newPodUpdateRigWith`, real machines/store/workflow/ask lane), P (`newPauseDaemonRig`, real pause rows and API), I (`newIdleRig`, real workspace-check/release lane), S (`newRig`, real Sandbox runtime with fake Kubernetes/controller/launchers), L (`newSessionRig`, real `launcher.Run` child generations), and D (`newIdleWakeRig`, whole daemon, real Sandbox runtime and launcher).
The stream draft also reuses `startListener`, `dial`, the real `Listener.register` path and a real old socket that sends no FIN.
The shared extraction helper does no ITF decoding or model simulation: those remain `modelreplay.Quint`, `RunOptions`, `Replay`, `State`, `Record`, and `List`.

The draft compares stored rounds/answers/sessions and runtime replacement calls, the effective `roundBound`, actual held-task delivery, pause stop rows/runtime stops, idle release teardown/decline state, tracked Sandbox pod UIDs, real Probe results, worker-stream frames/events, child environment values and authenticated HTTP completion statuses.
An enqueued update ask is not treated as a published ask; the production lane runs it.
The round rig's asynchronous posts are settled before comparing their stored result.
A project pause opens and queues its stop in one API call, while the model exposes the pause, ask and executor decision separately; the draft compares the stop's completed effect at `decide-stop`, after the real executor had an opportunity to run.
The whole-daemon idle rig similarly compares at the periodic idle-decision event, not at the activity input that made a future pass eligible.
The nonbreaking-disk control uses the baseline's existing controller-request route (`newPodUpdateRoute(...).answered(..., requestedRound)`).
Its actual declared drift constant is `runtime.DriftRoleOverlays`.
This exercises the production nonbreaking disk-keep decision; it does not claim baseline support for a later start-waits drift declaration.
Those scheduling alignments are not actual-side policy implementations.

Expected differences below are source-grounded hypotheses for the run, not observed red results:

| Draft case | Expected first difference | Owner and fixing test |
| --- | --- | --- |
| named_end | A shorter grace can move the baseline's effective end/replacement before the ask's end. | p6, `TestPodUpdateRoundEndRecordedAtItsOpeningSurvivesAShorterGrace`. |
| pause_subagent, pause_job, pause_late_report | Baseline pause stops without the newest-work or late-settle-report hold. | p10b, the corresponding `TestAPauseStopWaitsFor*` and `TestAPauseStopReadsAReportThatArrivesAfterTheTurnsEnd`. |
| before_hello | Baseline launcher binding still names the vanished old UID and can replace the remade pod. | p11, `TestALaunchKeepsTheRunningPodTheSandboxRemadeAfterAHandDelete`. |
| silent_launcher, disconnected_launcher | At 300 seconds Probe still reports Alive/Uncertain rather than hung/gone. | p9, `TestALauncherSilentForFiveMinutesIsAHungPod`, `TestADisconnectedLauncherForFiveMinutesIsAHungPod`. |
| content_drift | No mounted-key content digest is read, so changed keys produce no content reason. | p6, `TestAChangedConfigMapKeyIsDriftAndAnUnchangedOneIsNot`. |
| new_hello | Any still-bound socket rejects the newer generation. | p9, `TestANewerGenerationHelloDisplacesTheOlderConnection`. |
| same_hello | Duplicate is refused, but the refusal lacks the required token/peer/bound-peer fields. | p9, refusal log coverage of INFRA-4021 R5. |
| disabled_environment | Baseline has no NATS environment-removal policy, so inherited addresses/lock can remain. | p3, `TestEachRoleGetsTheTestNATSAddress` and setting-off rows. |
| leave_work, refresh_work | Existing daemon suspension/refresh does not hold for reported background work. | p10a, `TestEachStopRowActsAtItsBound` and gate-table work rows. |
| look_bound | Existing daemon suspension has no new ten-minute stop-row deadline. | p10a, the between-look row of `TestEachStopRowActsAtItsBound`. |
| orphan_dirty | Existing confirmed-orphan sweep can delete a pod without consulting its available dirty workspace reply. | p10a, orphan row of `TestEachStopRowActsAtItsBound`. |
| old_completion | An old-contract completion with an unknown body field is decoded before its stale-contract refusal. | p6, `TestACompletionFromAnOlderPluginContractInATurnIsRefusedAsStale`. |

Controls are round background/freshness/dirty-disk behavior, legacy grace, held-task release, idle clean/dirty/unread release, after-hello adoption, failed Secret read, absent digest, and the PostgreSQL environment across generations.
They are not called passes until their captured run says so.
`interfaces.md` lists all unavailable operations and the exact reasons they cannot be judged as baseline behavior through the existing interfaces.
A compilation failure is an interface/build gap, never a behavioral finding or pass.

## Scope gaps and adjacent protocols

The requirement map distinguishes executable protocol rules from rendering, access-control and live-platform checks.
The following implementation details are also outside this protocol's state, with their owners rather than an invented daemon simulator:

- Claim launch/resume selection, registration retries/deadlines, failure budgets, suspension-source ranking, prompt retirement and fresh-session HTTP lifecycle are m-claim's protocol.
  This model states the pod gate's no-charge/no-deadline result and keeps saved session identities at replacements; it does not create another claim machine.
- Admission/tree generation, cleanup reservations, claim ownership, and `authorize`/`due` callback facts still belong to their existing callers.
  Permits do not replace them.
  The model represents failed reads, a later turn and a recorded partial act; it does not prove PostgreSQL advisory locks, Kubernetes UID/resourceVersion preconditions, informer delivery, foreground garbage collection, Secret credential caching, token exchange or filesystem serialization.
- The launch pod-decision table covers all pod replacement/refusal origins, but credential provisioning, overlay/session-store serialization, leak-check tar transfer, child command framing and the Kubernetes retry loops are I/O subprotocols left to their existing Sandbox/launcher tests.
  The replay reaches the real entry point rather than substituting these operations.
- The fleet limits have separate remaining open slots and per-minute budget, plus the last opening's time.
  A room hold spends neither; a round's end releases its slot; an opening spends both; the 50-second opening gap and restart's loss of the in-memory minute record are retained.
  Cross-issue fairness and pruning of in-flight fleet posts remain the existing limits implementation, not a second scheduler.
- The liveness probe manifest, service image binary, memory guard, namespace/PID-1 lifetime and production RBAC require p3/p9/p11's real launcher/image/live proofs.
  The pod's shared PostgreSQL server is never killed or reset for this draft.
  Its connection URL is only `LEGION_TEST_PG_DSN`.

m-claim owns claim lifecycle, m-delivery owns outbox waiting/delivery and role-message end rules, m-hold owns capacity pacing, and m-fold owns tree/workflow facts.
A pod event supplies each of them its own protocol result: displacement, a suspended role, released held work, or a waiting launch.
The manifest at this workspace's base contained fixture and airlock only; neither owns any of these pod rules.
The role-epoch and ingest-fold rigs planned by INFRA-6366 extend m-claim/m-delivery/m-fold rather than introducing another pod or claim protocol.
The issue-pod live driver of p11 extends this model at the daemon/Sandbox/launcher boundary.

## Second reader

No independent second reading is recorded yet.
It is required before merge and is not replaced by the source inventory or the authoring pass.
Research before the host fallback used Anthropic Claude Opus 5.5.
The Quint modules, replay drafts and metadata were authored after that fallback by OpenAI GPT-6.1 Sol.
No model file had been written before the fallback.
The reuse, quality and efficiency checklists were read inline because this worker exposes no subagent-dispatch tool.
No separate reviewer result or independent semantic approval is claimed.

## Local commands and evidence

All final checks are **NOT RUN** in this authoring handoff, by the check protocol for this batch.
The full captured check batch is `m-pod-evidence/check-batch.sh`.
It uses the installed tools and bounded Go environment, runs no Java/TLC, no whole-package/module suite and no race build.
The separately granted compile-only command is captured in `m-pod-evidence/compile.log`; it is not a replay result.

```sh
env GOCACHE=/legion/scratch/tmp/m-claim-go-build GOMODCACHE=/legion/scratch/tmp/m-claim-go-mod GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1 GOWORK=/legion/scratch/tmp/pod-at-5dd96109.0mC9rx/go.work go -C /legion/scratch/tmp/pod-at-5dd96109.0mC9rx/packages/daemon test -trimpath -count=1 -parallel=1 -run '^$' ./internal/daemon ./internal/runtime/sandbox ./internal/launcher ./internal/stream
```

It exited 1 after 802.31 seconds:

```text
# github.com/sjawhar/legion/daemon/internal/daemon [github.com/sjawhar/legion/daemon/internal/daemon.test]
internal/daemon/issue_pod_model_replay_test.go:57:71: undefined: runtime.DriftRoles
FAIL	github.com/sjawhar/legion/daemon/internal/daemon [build failed]
ok  	github.com/sjawhar/legion/daemon/internal/runtime/sandbox	0.109s [no tests to run]
ok  	github.com/sjawhar/legion/daemon/internal/launcher	0.048s [no tests to run]
ok  	github.com/sjawhar/legion/daemon/internal/stream	0.033s [no tests to run]
FAIL
compile exit status: 1
```

The draft now uses the actual baseline constant `runtime.DriftRoleOverlays` and its existing controller route for the nonbreaking-round control.
That was an authoring compilation correction, not a behavioral finding or a proven missing interface.
The corrected draft and later added cases have not had another Go run.

The batch runs validation; typecheck and all named tests while selecting the fault-free witness `aPermittedStopRuns`; fixed-seed 1,000-sample simulation at 12 steps including every fault; spec tree and exact formal-model selector equality; pinned Biome; generated reads equality; and the named historical replay.
The simulation writes `sim.jsonl` and `sim-summary.md` in evidence.
The script records each exact command, full output and exit status, including a red historical replay.
No source observation, authored witness or unrun command in this README is a proof verdict.
