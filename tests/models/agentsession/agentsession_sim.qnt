// Samples the protocol state for witnesses, holds, and planted faults without the log history.
module agentsessionSim {
  import bounds.* from "./bounds"
  import protocol(DRIVERS = DRIVERS, CALLS = CALLS, DELIVERIES = DELIVERIES, MAX_SENDS = MAX_SENDS, MAX_EPOCH = MAX_EPOCH, MAX_CRASHES = MAX_CRASHES) as P from "./protocol"

  action init = P::init
  action step = P::stepWeighted

  val NoLostInput = P::NoLostInput
  val OneResultPerCall = P::OneResultPerCall
  val NoSecondStart = P::NoSecondStart
  val FencedWrites = P::FencedWrites
  val CheckpointKeepsPairs = P::CheckpointKeepsPairs
  val MayHaveRunOnlyWithoutRecord = P::MayHaveRunOnlyWithoutRecord
  val NoStartAfterNewerReconcile = P::NoStartAfterNewerReconcile
  val NoStartAfterCancel = P::NoStartAfterCancel
  val NotStartedOnlyWithoutStart = P::NotStartedOnlyWithoutStart
  val NoTurnFromInputAfterStop = P::NoTurnFromInputAfterStop
  val NoLiveProcessAtStopComplete = P::NoLiveProcessAtStopComplete
  val NoStartInRetiredInstance = P::NoStartInRetiredInstance
  val NoUnticketedFork = P::NoUnticketedFork
  val NoLaunchAfterSeal = P::NoLaunchAfterSeal
  val NoUnchallengedDrain = P::NoUnchallengedDrain
  val EmptyAfterChallenge = P::EmptyAfterChallenge
  val FenceClosesOpenCalls = P::FenceClosesOpenCalls
  val ChargesOnce = P::ChargesOnce
  val EndsTurnAfterAllResults = P::EndsTurnAfterAllResults
  val duplicateAcknowledged = P::duplicateAcknowledged
  val staleDriverActive = P::staleDriverActive
  val attachedAfterReconcile = P::attachedAfterReconcile
  val mayHaveRunMarked = P::mayHaveRunMarked
  val checkpointCoversCall = P::checkpointCoversCall
  val cancelKilledRunning = P::cancelKilledRunning
  val attachedWhileStarting = P::attachedWhileStarting
  val launchRightOpen = P::launchRightOpen
  val drainChallenged = P::drainChallenged
  val notStartedReported = P::notStartedReported
  val continuedAfterStop = P::continuedAfterStop
  val stopCompletedAfterFence = P::stopCompletedAfterFence
  val startedThenCancelledByStop = P::startedThenCancelledByStop
  val refusedThenCompleted = P::refusedThenCompleted
  val fenceClosedOpenCall = P::fenceClosedOpenCall
  val twoCyclesOnOneExecutor = P::twoCyclesOnOneExecutor
}
