// The schedules of the legacy CONTROL operations: the races for the two claims, a known and an
// uncertain result, the late real result beside its operation key, after a clearing reset and after a
// generation move, the results of executors that did not win the start, the reuse of a bound id, and
// the closes of a move, of an aborted one and of one whose lease was lost.
module lease_control_schedules {
  import role_epoch as R from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_control.* from "./lease_control"
  import lease_control_state.* from "./lease_control_state"

  action init: bool = all { R::claimsInit, apply(CONTROL_NOW), initControls }
  action step: bool = controlStep

  pure val FIRST_CALLER = controlBinding(1, 1, 1)
  pure val SECOND_CALLER = controlBinding(2, 2, 2)

  def answered(answer: str): bool = controls.event.answer == answer
  def headOf(g: int): ControlHead = controls.keys.get(g).head
  def recordAt(g: int): ControlRecord = controls.keys.get(g).records.get(1)

  run dispatched: bool = init.then(controlAdmit(1, FIRST_CALLER)).then(controlDispatch(1))
  run acted: bool = dispatched.then(controlStart(1, FIRST_EXECUTOR)).then(controlAct(1))
  run uncertain: bool = acted.then(controlLoseAnswer(1)).then(controlUncertain(1)).then(controlEnd(1))

  // Results of the first act from each executor and for each attempt that did not win the start: each
  // is stale, and the id stays uncertain.
  run othersCannotResolve(before: bool): bool =
    before
      .then(controlResult(1, RESTARTED_EXECUTOR, RESTARTED_EXECUTOR, 1, 2))
      .expect(answered("stale"))
      .then(controlResult(1, RESTARTED_EXECUTOR, FIRST_EXECUTOR, 1, 2))
      .expect(answered("stale"))
      .then(controlResult(1, OTHER_EXECUTOR, FIRST_EXECUTOR, 1, 2))
      .expect(answered("stale"))
      .then(controlResult(1, OTHER_KIND_EXECUTOR, FIRST_EXECUTOR, 1, 2))
      .expect(answered("stale"))
      .then(controlResult(1, FIRST_EXECUTOR, FIRST_EXECUTOR, 2, 2))
      .expect(answered("stale"))
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("effect_unknown"))

  // Each claim has one winner, a start that states no instance wins none, and no duplicate dispatch or
  // start runs a second act.
  run oneDispatchAndOneStartWinTest =
    init
      .then(controlAdmit(1, FIRST_CALLER))
      .then(controlStart(1, FIRST_EXECUTOR))
      .expect(answered("claimed"))
      .then(controlDispatch(1))
      .expect(answered("won"))
      .then(controlDispatch(1))
      .expect(answered("claimed"))
      .then(controlStart(1, UNSTATED_EXECUTOR))
      .expect(answered("no_instance") and controlKeys.head.open == 0)
      .then(controlStart(1, FIRST_EXECUTOR))
      .expect(answered("won"))
      .then(controlStart(1, OTHER_EXECUTOR))
      .expect(answered("claimed"))
      .then(controlStart(1, FIRST_EXECUTOR))
      .expect(answered("claimed"))
      .then(controlAct(1))
      .then(controlDispatch(1))
      .expect(answered("claimed") and controls.acts.get(1) == 1 and controlKeys.head.open == 1)

  // A result before any start is stale. The real result deletes the operation key and replays
  // unchanged, also after another result of its own executor.
  run knownResultReplaysTest =
    dispatched
      .then(controlResult(1, FIRST_EXECUTOR, FIRST_EXECUTOR, 1, 1))
      .expect(answered("stale"))
      .then(controlStart(1, FIRST_EXECUTOR))
      .then(controlAct(1))
      .then(controlResult(1, FIRST_EXECUTOR, FIRST_EXECUTOR, 1, 1))
      .expect(answered("result") and not(controls.event.stale) and controlKeys.head.open == 0 and controlKeys.operations == Map())
      .then(controlResult(1, FIRST_EXECUTOR, FIRST_EXECUTOR, 1, 2))
      .expect(answered("conflict"))
      .then(controlResult(1, FIRST_EXECUTOR, FIRST_EXECUTOR, 1, 1))
      .expect(answered("result"))
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("result") and controls.event.result == 1)

  // A lost answer freezes the id, which never acts again, and a new id runs its own act.
  run lostAnswerFreezesTheIdTest =
    uncertain
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("effect_unknown"))
      .then(controlDispatch(1))
      .expect(answered("claimed"))
      .then(controlStart(1, RESTARTED_EXECUTOR))
      .expect(answered("claimed") and controls.acts.get(1) == 1)
      .then(controlAdmit(2, SECOND_CALLER))
      .then(controlDispatch(2))
      .then(controlStart(2, RESTARTED_EXECUTOR))
      .then(controlAct(2))
      .then(controlResult(2, RESTARTED_EXECUTOR, RESTARTED_EXECUTOR, 2, 2))
      .then(controlRetry(2, SECOND_CALLER))
      .expect(answered("result") and controls.event.result == 2 and controlRecord(1).state == "effect_unknown")

  // An executor that crashed between its start claim and its act leaves the id uncertain.
  run crashBeforeTheActFreezesTheIdTest =
    dispatched
      .then(controlStart(1, FIRST_EXECUTOR))
      .then(controlEnd(1))
      .then(controlStart(1, RESTARTED_EXECUTOR))
      .expect(answered("claimed"))
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("effect_unknown") and controls.acts.get(1) == 0)

  // While the operation key exists, only its winner's late result deletes it and lowers the count.
  run lateResultBesideItsKeyTest =
    othersCannotResolve(uncertain)
      .expect(controlKeys.head.open == 1 and controlKeys.operations.keys() == Set(1))
      .then(controlResult(1, FIRST_EXECUTOR, FIRST_EXECUTOR, 1, 1))
      .expect(answered("result") and not(controls.event.stale) and controlKeys.head.open == 0 and controlKeys.operations == Map())
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("result") and controls.event.result == 1)

  // A clearing reset deleted the operation key: the winner's late result writes the record alone.
  run lateResultAfterAResetTest =
    othersCannotResolve(uncertain
      .then(controlResetStart(1))
      .then(controlAdmit(2, SECOND_CALLER))
      .then(controlDispatch(2))
      .then(controlStart(2, OTHER_EXECUTOR))
      .expect(answered("unavailable"))
      .then(controlResetResult)
      .expect(controlKeys.head.open == 0 and controlKeys.head.clearing == 0 and controlKeys.operations == Map())
      .then(controlStart(2, OTHER_EXECUTOR))
      .expect(answered("won")))
      .then(controlResult(1, FIRST_EXECUTOR, FIRST_EXECUTOR, 1, 1))
      .expect(answered("result") and controls.event.stale and controlKeys.head.open == 1 and controlKeys.operations.keys() == Set(2))
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("result"))

  // The starts wait for a clearing reset until its attempt ended, and for a place on the full head.
  run startsWaitForAResetAndAPlaceTest =
    uncertain
      .then(controlAdmit(2, SECOND_CALLER))
      .then(controlDispatch(2))
      .then(controlResetStart(1))
      .then(controlStart(2, OTHER_EXECUTOR))
      .expect(answered("unavailable"))
      .then(controlEnd(CONTROL_RESET))
      .then(controlStart(2, OTHER_EXECUTOR))
      .expect(answered("won") and controlKeys.head.open == 2)
      .then(controlStart(2, OTHER_EXECUTOR))
      .expect(answered("unavailable"))
      .then(controlResetResult)
      .then(controlStart(2, OTHER_EXECUTOR))
      .expect(answered("claimed") and controlKeys.head.open == 1)

  // A second clearing reset takes the key that the first one left. Its own attempt still runs, so a
  // move's drain waits for it.
  run secondResetHoldsTheDrainTest =
    uncertain
      .then(controlResetStart(1))
      .then(controlEnd(CONTROL_RESET))
      .then(controlResetResult)
      .then(controlAdmit(2, SECOND_CALLER))
      .then(controlDispatch(2))
      .then(controlStart(2, OTHER_EXECUTOR))
      .then(controlEnd(2))
      .then(controlResetStart(2))
      .then(controlPrepare)
      .then(controlDrain)
      .expect(answered("running") and controlKeys.head.open == 1)

  // The cleared key's own real result lands before the reset's, which then lowers no count.
  run lateResultBeforeTheResetsResultTest =
    uncertain
      .then(controlResetStart(1))
      .then(controlResult(1, FIRST_EXECUTOR, FIRST_EXECUTOR, 1, 1))
      .expect(not(controls.event.stale) and controlKeys.head.open == 0)
      .then(controlResetResult)
      .expect(controlKeys.head.open == 0 and controlKeys.head.clearing == 0 and controlKeys.operations == Map())

  // The new generation holds the uncertain record and no operation key: the winner's late result
  // writes the new copy, and no head and no key of either generation changes.
  run lateResultAfterAGenerationMoveTest =
    othersCannotResolve(uncertain.then(controlGeneration(false)))
      .then(controlResult(1, FIRST_EXECUTOR, FIRST_EXECUTOR, 1, 1))
      .expect(answered("result") and controls.event.stale and headOf(2) == NO_HEAD and headOf(1).open == 1)
      .expect(recordAt(1).state == "effect_unknown" and recordAt(2).state == "done")
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("result"))

  // The same for an operation still running at the move, which no answer had marked.
  run runningOperationsResultAfterAGenerationMoveTest =
    othersCannotResolve(acted.then(controlGeneration(false)))
      .expect(recordAt(2).state == "started")
      .then(controlResult(1, FIRST_EXECUTOR, FIRST_EXECUTOR, 1, 1))
      .expect(answered("result") and controls.event.stale and headOf(2) == NO_HEAD)
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("result"))

  // A receiver that lost the start claim resolves nothing beside the key, after a reset and after a
  // generation move.
  run losingStartResolvesNothingTest =
    dispatched
      .then(controlStart(1, FIRST_EXECUTOR))
      .then(controlStart(1, RESTARTED_EXECUTOR))
      .expect(answered("claimed"))
      .then(controlAct(1))
      .then(controlResult(1, RESTARTED_EXECUTOR, FIRST_EXECUTOR, 1, 2))
      .expect(answered("stale") and controlKeys.head.open == 1)
      .then(controlEnd(1))
      .then(controlResetStart(1))
      .then(controlResetResult)
      .then(controlResult(1, RESTARTED_EXECUTOR, FIRST_EXECUTOR, 1, 2))
      .expect(answered("stale") and controlKeys.head.open == 0)
      .then(controlGeneration(false))
      .then(controlResult(1, RESTARTED_EXECUTOR, FIRST_EXECUTOR, 1, 2))
      .expect(answered("stale"))
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("effect_unknown"))

  // Each changed part of the binding is refused under the bound id.
  run boundIdRefusesReuseTest =
    acted
      .then(controlResult(1, FIRST_EXECUTOR, FIRST_EXECUTOR, 1, 1))
      .then(controlRetry(1, { ...FIRST_CALLER, kind: "send" }))
      .expect(answered("reuse"))
      .then(controlRetry(1, { ...FIRST_CALLER, owner: 2 }))
      .expect(answered("reuse"))
      .then(controlRetry(1, { ...FIRST_CALLER, scope: 2 }))
      .expect(answered("reuse"))
      .then(controlRetry(1, { ...FIRST_CALLER, role: 2 }))
      .expect(answered("reuse"))
      .then(controlRetry(1, { ...FIRST_CALLER, command: 2, digest: 2 }))
      .expect(answered("reuse"))
      .then(controlRetry(1, { ...FIRST_CALLER, digest: 2 }))
      .expect(answered("reuse"))
      .then(controlRetry(1, { ...FIRST_CALLER, attempt: 2 }))
      .expect(answered("reuse"))
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("result"))

  // A move closes an id that never started, and no start follows the close, also in a generation
  // whose head is open. The retry is admitted fresh once, and a second retry answers from its record.
  run moveClosesAnIdThatNeverStartedTest =
    dispatched
      .then(controlPrepare)
      .then(controlStart(1, FIRST_EXECUTOR))
      .expect(answered("unavailable"))
      .then(controlQuiesce)
      .then(controlCommitActivation)
      .expect(answered("undecided"))
      .then(controlStage(1, 1))
      .then(controlStage(1, 1))
      .expect(answered("stands"))
      .then(controlClose(1))
      .expect(answered("nothing"))
      .then(controlCommitActivation)
      .expect(controlRecord(1).state == "dispatched")
      .then(controlClose(1))
      .expect(answered("never_executed") and controlKeys.stages == Map())
      .then(controlStart(1, FIRST_EXECUTOR))
      .expect(answered("unavailable"))
      .then(controlGeneration(false))
      .then(controlStart(1, FIRST_EXECUTOR))
      .expect(answered("closed"))
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("fresh"))
      .then(controlSupersede(1))
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("in_flight") and controls.acts.get(1) == 0)

  // A start that won before the move closes uncertain, once its attempt ended and the move deleted its
  // key, and its winner's late result still lands. The generation's copy carries the decision that the
  // lease committed.
  run moveClosesAWonStartUncertainTest =
    acted
      .then(controlPrepare)
      .then(controlDrain)
      .expect(answered("running"))
      .then(controlEnd(1))
      .then(controlQuiesce)
      .expect(answered("undrained"))
      .then(controlDrain)
      .expect(answered("drained") and controlKeys.head.open == 0)
      .then(controlQuiesce)
      .then(controlStage(1, 1))
      .then(controlCommitActivation)
      .then(controlGeneration(false))
      .then(controlClose(1))
      .expect(answered("effect_unknown") and controlRecord(1).closedBy == 1)
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("effect_unknown"))
      .then(controlGeneration(false))
      .then(controlResult(1, FIRST_EXECUTOR, FIRST_EXECUTOR, 1, 1))
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("result") and controlRecord(1).closedBy == 1)

  // A real result that lands between the commit's decision and its application stays.
  run resultBeforeTheCloseStaysTest =
    acted
      .then(controlPrepare)
      .then(controlEnd(1))
      .then(controlDrain)
      .then(controlQuiesce)
      .then(controlStage(1, 1))
      .then(controlCommitActivation)
      .then(controlResult(1, FIRST_EXECUTOR, FIRST_EXECUTOR, 1, 1))
      .then(controlClose(1))
      .expect(answered("kept") and controlRecord(1).closedBy == 0 and controlKeys.stages == Map())
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("result"))

  // A move holds the role: no id is admitted, so each one that is open is in what the move decides.
  // After the commit a new id goes through the lease.
  run moveAdmitsNoIdTest =
    init
      .then(controlPrepare)
      .then(controlAdmit(1, FIRST_CALLER))
      .expect(answered("preparing") and controlKeys.records == Map())
      .then(controlQuiesce)
      .then(controlCommitActivation)
      .then(controlAdmit(1, FIRST_CALLER))
      .expect(answered("leased") and controlKeys.records == Map())

  // A decision of an aborted move closes nothing and holds for no later move, which decides the id
  // again: by then a start has won.
  run abortedMoveClosesNothingTest =
    dispatched
      .then(controlPrepare)
      .then(controlQuiesce)
      .then(controlStage(1, 1))
      .then(controlDeadline)
      .then(controlAbort)
      .then(controlClose(1))
      .expect(answered("nothing"))
      .then(controlStart(1, FIRST_EXECUTOR))
      .expect(answered("won"))
      .then(controlEnd(1))
      .then(controlPrepare)
      .then(controlDrain)
      .then(controlQuiesce)
      .then(controlCommitActivation)
      .expect(answered("undecided"))
      .then(controlStage(1, 1))
      .expect(answered("mismatch"))
      .then(controlStage(1, 2))
      .expect(answered("staged"))
      .then(controlCommitActivation)
      .then(controlClose(1))
      .expect(answered("effect_unknown") and controlRecord(1).closedBy == 2)

  // A move closes an id, its retry is admitted, and the lease is lost. The next move closes the retry,
  // whose own retry is admitted. The first move's driver then neither decides nor closes that one, which
  // no stored value tells from the admission that it did close.
  run lateMoveClosesNoRetryTest =
    dispatched
      .then(controlPrepare)
      .then(controlQuiesce)
      .then(controlStage(1, 1))
      .then(controlCommitActivation)
      .then(controlClose(1))
      .then(controlSupersede(1))
      .then(controlClose(1))
      .expect(answered("nothing"))
      .then(controlGeneration(true))
      .then(controlDispatch(1))
      .expect(answered("won"))
      .then(controlPrepare)
      .then(controlStage(1, 1))
      .expect(answered("not_quiesced"))
      .then(controlQuiesce)
      .then(controlStage(1, 2))
      .then(controlCommitActivation)
      .then(controlClose(1))
      .expect(answered("never_executed") and controlRecord(1).closedBy == 2)
      .then(controlSupersede(1))
      .then(controlStage(1, 1))
      .expect(answered("mismatch"))
      .then(controlClose(1))
      .expect(answered("nothing") and controlRecord(1) == admitted(FIRST_CALLER) and controls.admissions.get(1) == 3)

  // Where the lease is lost after a close, the retry takes the open head, and waits while the next move
  // holds the role.
  run retryAfterALostLeaseTest =
    dispatched
      .then(controlPrepare)
      .then(controlQuiesce)
      .then(controlStage(1, 1))
      .then(controlCommitActivation)
      .then(controlClose(1))
      .then(controlGeneration(true))
      .then(controlPrepare)
      .then(controlSupersede(1))
      .expect(answered("preparing") and controlRecord(1).state == "never_executed")
      .then(controlDeadline)
      .then(controlAbort)
      .then(controlSupersede(1))
      .expect(answered("admitted"))
      .then(controlDispatch(1))
      .then(controlStart(1, FIRST_EXECUTOR))
      .expect(answered("won"))

  // An abort closes no record and opens the head, so the waiting start wins.
  run abortOpensTheHeadTest =
    dispatched
      .then(controlPrepare)
      .then(controlStart(1, FIRST_EXECUTOR))
      .expect(answered("unavailable"))
      .then(controlDeadline)
      .then(controlAbort)
      .expect(controlKeys.head.closed == 0 and controlRecord(1).state == "dispatched")
      .then(controlStart(1, FIRST_EXECUTOR))
      .expect(answered("won"))

  // A known and an uncertain id keep their bindings, attempts and answers through a move, which has
  // nothing to decide for either, and two generations.
  run idsFreezeAcrossMovesTest =
    uncertain
      .then(controlAdmit(2, SECOND_CALLER))
      .then(controlDispatch(2))
      .then(controlStart(2, OTHER_EXECUTOR))
      .then(controlAct(2))
      .then(controlResult(2, OTHER_EXECUTOR, OTHER_EXECUTOR, 2, 2))
      .then(controlGeneration(false))
      .then(controlPrepare)
      .then(controlQuiesce)
      .then(controlCommitActivation)
      .expect(answered("active"))
      .then(controlGeneration(false))
      .expect(controlRecord(1).executor == FIRST_EXECUTOR and controlRecord(2).executor == OTHER_EXECUTOR)
      .then(controlRetry(1, FIRST_CALLER))
      .expect(answered("effect_unknown"))
      .then(controlRetry(2, SECOND_CALLER))
      .expect(answered("result") and controls.event.result == 2)
      .then(controlRetry(2, FIRST_CALLER))
      .expect(answered("reuse"))
}

