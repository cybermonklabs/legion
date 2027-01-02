// Temporal instance of the real safety protocol. One call and one delivery keep TLC's
// liveness graph small; two drivers and two epochs still exercise fenced recovery.
module liveness {
  import protocol(
    DRIVERS = Set("d1", "d2"), CALLS = Set("c1"), DELIVERIES = Set("u1"),
    MAX_SENDS = Map("u1" -> 1), MAX_EPOCH = 2, MAX_CRASHES = 1,
  ) as P from "../agentsession/protocol"

  // The driver persists consecutive session-local resume failures outside the core log.
  // The first such failure represents a permanently unresumable session in this model;
  // later retries cannot advance its core. A person releasing it starts a new recovery regime.
  var failures: int
  var reason: str

  action init = all { P::init, failures' = 0, reason' = "" }
  action keepSupervision = all { failures' = failures, reason' = reason }
  // Follow one canonical startup: acquire, commit and acknowledge the only input, start.
  // Before that startup finishes there is no turn to settle. After the end, only stutter.
  action advance = all {
    failures == 0,
    any {
      all { P::leaseEpoch == 0, P::acquire("d1") },
      all {
        P::leaseEpoch == 1, P::turns == 0,
        any {
          P::clientSend("u1"), P::gwCommit("u1"), P::gwAck("u1"),
          all { P::acked.contains("u1"), P::startTurn("d1") },
        },
      },
      all {
        P::running != 0,
        any { P::driverStep, P::executorStep, P::expireOrphan },
      },
    },
    keepSupervision,
  }
  // The single delivery was already acknowledged at startup. The only client action
  // left is cancellation, which is possible but is not subject to fairness.
  action clientCancel = all { failures == 0, P::gwCancel, keepSupervision }
  action protocolFault = all {
    failures == 0, P::running != 0, P::fault, keepSupervision,
  }
  action failedResume = all {
    P::running != 0,
    not(P::leaseLive),
    failures < 3,
    failures' = failures + 1,
    reason' = if (failures == 2) "session resume failed" else reason,
    P::keepGw, P::keepLease, P::keepDrivers, P::keepEx, P::keepLog, P::keepCrashes, P::keepGhost, P::keepSeq,
  }
  action retryResume = all { failures > 0, failedResume }
  // After the executor dies, the orphan wrapper eventually sees the closed gate.
  action toolwrapCloses = all {
    failures == 0, P::running != 0,
    nondet c = P::CALLS.oneOf()
    P::toolwrapGateClosed(c),
    keepSupervision,
  }
  action stutter = all {
    keepSupervision,
    P::keepGw, P::keepLease, P::keepDrivers, P::keepEx, P::keepLog, P::keepCrashes, P::keepGhost, P::keepSeq,
  }
  action step = any { advance, clientCancel, protocolFault, failedResume, stutter }

  val vars = (
    P::pending, P::toAck, P::acked, P::sends, P::cancelSent, P::leaseEpoch, P::leaseLive,
    P::drvEpoch, P::drvPhase, P::drvSent, P::drvKilled, P::drvMissing,
    P::inbox, P::busyCall, P::busyEpoch, P::newest, P::records, P::keptProofs,
    P::inputs, P::unseen, P::turns, P::turnOver, P::cancelAsked, P::cancelledTurns,
    P::planTurn, P::replyNo, P::plannedBefore, P::doneBefore, P::plans, P::startEpoch,
    P::startCancelled, P::results, P::statuses, P::unreachableSettled, P::maxEpoch,
    P::unfenced, P::checkpointed, P::coveredReplies, P::coveredResults, P::crashes,
    P::reconciledAt, P::starts, P::startedAfterOutcome, P::startedAfterNewer, P::startedAfterCancel,
    P::dupSeen,
    (P::pendingStops, P::stopCount, P::stopCut, P::childrenDone, P::completing),
    (P::waitingInputs, P::stopInputs, P::settlingInputs, P::settledInputs, P::consumedInputs, P::retryNeeded),
    (P::refusedBefore, P::completedAfterRefusal, P::stoppedOnce, P::continuedAfterCompletion, P::badTurnAfterCut),
    (P::stopCancelledTurns, P::completedWithFence, P::fenceClosedCalls, P::oldReportRedelivered),
    (P::sentAttempts, P::pendingAttempts, P::modelCharges, P::badModelAfterStop),
    (P::currentInc, P::gen, P::reaperAlive, P::lastStart, P::usedGenerations, P::lost),
    (P::reportsSent, P::reportsDelivered, P::fenced, P::callInc, P::callGeneration, P::callInstance, P::physicalLive),
    (P::instance, P::retired, P::retirements),
    (P::cgroupKilled, P::cgroupEmpty, P::cgroupSent, P::cgroupAccepted, P::badStopComplete, P::badRetiredStart),
    (P::reservedLaunch, P::claimedLaunch, P::closedLaunch, P::dupLaunch, P::badLaunch, P::badDrain, P::drainIssued),
    (P::lastReserve, P::drainCovers, P::settledThrough, P::settledBasis, P::pendingDeath),
    (P::rowSeq, P::genStarts, P::ticketEvents, P::reaperDrains, P::drainedGenerations),
    failures, reason,
  )
  // At the finite lease bound, a healthy session still has a driver. Production lease epochs do
  // not stop at two. This excludes outages that outlast every available driver, not tool losses.
  temporal stableLastLease = always(
    (P::running != 0 and failures == 0 and P::leaseEpoch == 2) implies P::leaseLive
  )
  // Progress includes available driver work, process exit and settling unreachable tools.
  // A continuously enabled orphan-gate close or retry of a known bad session also cannot starve.
  temporal fair = weakFair(advance, vars) and weakFair(toolwrapCloses, vars)
    and weakFair(retryResume, vars) and stableLastLease
  // Ending and starting are distinct protocol transitions, so reaching an idle state
  // discharges the obligation for the particular turn that was running.
  temporal TurnEventuallyEnds = fair implies
    always(P::running != 0 implies eventually(P::running == 0 or reason != ""))
}
