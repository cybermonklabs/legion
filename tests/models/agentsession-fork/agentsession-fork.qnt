module forkBounds {
  pure val DRIVERS = Set("d1", "d2")
  pure val MAX_INPUTS = 2
  pure val MAX_CALLS = 1
  pure val MAX_CHILDREN = 1
  pure val MAX_FORKS = 1
  pure val MAX_REWINDS = 2
  pure val MAX_CRASHES = 2
}

module agentsessionFork {
  import forkBounds.*
  import protocol(DRIVERS = DRIVERS, MAX_INPUTS = MAX_INPUTS, MAX_CALLS = MAX_CALLS, MAX_CHILDREN = MAX_CHILDREN, MAX_FORKS = MAX_FORKS, MAX_REWINDS = MAX_REWINDS, MAX_CRASHES = MAX_CRASHES) as P from "./protocol"

  action init = P::init
  action step = P::stepWeighted
  val ForkReadsFixedPrefix = P::ForkReadsFixedPrefix
  val NoStartAfterRewind = P::NoStartAfterRewind
  val AbandonedTurnOffLine = P::AbandonedTurnOffLine
  val RewindStopsChildren = P::RewindStopsChildren
  val LineMatchesTree = P::LineMatchesTree
  val InputsSurviveRewind = P::InputsSurviveRewind
  val OneRewindPerRequest = P::OneRewindPerRequest
  val forkedMidTurn = P::forkedMidTurn
  val rewoundWhileRunning = P::rewoundWhileRunning
  val rewoundInsideRunningTurn = P::rewoundInsideRunningTurn
  val rewoundToAbandoned = P::rewoundToAbandoned
  val inputRefusedDuringRewind = P::inputRefusedDuringRewind
  val childClosedByRewind = P::childClosedByRewind

  run queuedRewindsKeepCopyTest =
    init
      .then(P::acquire)
      .then(P::gwInputFrom("submit"))
      .then(P::gwRewindTo(1))
      .then(P::gwRewindTo(1))
      .then(P::writeOldest(3))
      .expect(P::pHead == 6 and P::pendingInputs == Set(6))
      .then(P::refuseInput)
      .expect(P::pHead == 6 and P::pendingInputs == Set(6))
      .then(P::writeOldest(4))
      .expect(InputsSurviveRewind and P::pendingInputs == Set(8) and
        P::previousSeq.get(8) == 6 and P::originalSeq.get(8) == 2 and P::listed.get(6) == 1)

  run reappendsBothInputsTest =
    init
      .then(P::acquire)
      .then(P::gwInputFrom("envoy"))
      .then(P::gwInputFrom("dispatch"))
      .then(P::gwRewindTo(1))
      .then(P::writeOldest(4))
      .expect(InputsSurviveRewind and P::pendingInputs == Set(6, 7) and
        P::sources.get(6) == "envoy" and P::sources.get(7) == "dispatch" and
        P::originalSeq.get(6) == 2 and P::originalSeq.get(7) == 3)

  action childEndAcrossCut(target: int): bool =
    init
      .then(P::acquire)
      .then(P::gwInputFrom("prompt"))
      .then(P::startTurn)
      .then(P::startChild)
      .then(P::endChild)
      .then(P::gwInputFrom("child_end"))
      .then(P::gwRewindTo(target))
      .then(P::applyCancel)
      .then(P::endTurn)
      .then(P::writeOldest(6))
      .expect(InputsSurviveRewind and P::pendingInputs == Set(10) and
        P::sources.get(10) == "child_end" and P::originalSeq.get(10) == 5 and
        P::lineAt.get(P::pHead).contains(P::childParentSeq) == (target == 4))

  run reappendsKeptChildEndTest = childEndAcrossCut(4)
  run reappendsAbandonedChildEndTest = childEndAcrossCut(1)
}

module agentsessionForkTlc {
  import forkBounds.*
  import protocol(DRIVERS = DRIVERS, MAX_INPUTS = MAX_INPUTS, MAX_CALLS = MAX_CALLS, MAX_CHILDREN = MAX_CHILDREN, MAX_FORKS = MAX_FORKS, MAX_REWINDS = MAX_REWINDS, MAX_CRASHES = MAX_CRASHES) as P from "./protocol"

  action init = P::init
  action step = P::stepOnce
  val ForkReadsFixedPrefix = P::ForkReadsFixedPrefix
  val NoStartAfterRewind = P::NoStartAfterRewind
  val AbandonedTurnOffLine = P::AbandonedTurnOffLine
  val RewindStopsChildren = P::RewindStopsChildren
  val LineMatchesTree = P::LineMatchesTree
  val InputsSurviveRewind = P::InputsSurviveRewind
  val OneRewindPerRequest = P::OneRewindPerRequest
  val forkedMidTurn = P::forkedMidTurn
  val rewoundWhileRunning = P::rewoundWhileRunning
  val rewoundInsideRunningTurn = P::rewoundInsideRunningTurn
  val rewoundToAbandoned = P::rewoundToAbandoned
  val inputRefusedDuringRewind = P::inputRefusedDuringRewind
  val childClosedByRewind = P::childClosedByRewind
}

module agentsessionForkInd {
  import forkBounds.*
  import protocol(DRIVERS = DRIVERS, MAX_INPUTS = MAX_INPUTS, MAX_CALLS = MAX_CALLS, MAX_CHILDREN = MAX_CHILDREN, MAX_FORKS = MAX_FORKS, MAX_REWINDS = MAX_REWINDS, MAX_CRASHES = MAX_CRASHES) as P from "./protocol"

  action init = P::init
  action step = P::stepOnce
  val ForkReadsFixedPrefix = P::ForkReadsFixedPrefix
  val NoStartAfterRewind = P::NoStartAfterRewind
  val AbandonedTurnOffLine = P::AbandonedTurnOffLine
  val RewindStopsChildren = P::RewindStopsChildren
  val LineMatchesTree = P::LineMatchesTree
  val InputsSurviveRewind = P::InputsSurviveRewind
  val OneRewindPerRequest = P::OneRewindPerRequest

  val TypeOK = P::TypeOK
  val Bounds = P::Bounds
  val IndInv = TypeOK and Bounds and P::InvHistory and P::InvTurnCut and P::InvOutbox and P::InvInputs and P::InvRequests
}
