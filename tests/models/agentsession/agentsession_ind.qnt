// The module of the inductive check: IndInv holds initially, every step keeps it, and it implies
// each property. TypeOK gives each variable a finite set, which Apalache needs because it starts
// the step check from any state IndInv allows. It has its own file so that compiling it reads only
// the protocol and the bounds, not the scripted runs in agentsession.qnt.
module agentsessionInd {
  import bounds.* from "./bounds"
  import protocol(DRIVERS = DRIVERS, CALLS = CALLS, DELIVERIES = DELIVERIES, MAX_SENDS = MAX_SENDS, MAX_EPOCH = MAX_EPOCH, MAX_CRASHES = MAX_CRASHES) as P from "./protocol"

  action init = P::init
  action step = P::stepOnce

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
  pure val INCS = 1.to(MAX_CRASHES + 1)
  pure val GENS = 1.to(CALLS.size() + MAX_CRASHES)
  pure val INSTANCES = 1.to(3)
  pure val GEN_RECORDS = tuples(INCS, GENS, INSTANCES).map(t => { inc: t._1, generation: t._2, instance: t._3 })
  pure val PROCESSES =
    tuples(CALLS.union(Set("", P::HELPER)), INCS, GENS, INSTANCES).map(t => { call: t._1, inc: t._2, generation: t._3, instance: t._4 })
  // A cutoff and a retirement head are log sequences now, not start counts, so their range is
  // the log's. ROWS_MAX bounds the rows one trace of this instance can commit.
  pure val ROWS_MAX = 64
  pure val ROWS = 0.to(ROWS_MAX)
  pure val REPORTS = tuples(INCS, GENS, 0.to(2), ROWS).map(t => { inc: t._1, generation: t._2, request: t._3, cutoff: t._4 })
  pure val CGROUP_REPORTS = tuples(INCS, INSTANCES, 1.to(2), ROWS).map(t => { inc: t._1, instance: t._2, request: t._3, cutoff: t._4 })
  pure val DEATHS = tuples(INCS, INSTANCES).map(t => { inc: t._1, instance: t._2 })
  pure val START_MARKS = tuples(GEN_RECORDS, ROWS).map(t => { gen: t._1, seq: t._2 })
  pure val MODEL_CHARGES = tuples(P::MODEL_ATTEMPTS, 1.to(2), Bool, Bool).map(t => { attempt: t._1, usage: t._2, metered: t._3, estimated: t._4 })
  pure val EPOCHS = 0.to(MAX_EPOCH)
  // Bounds keeps turns within the deliveries and call-planning replies within the calls: 2 each.
  pure val TURNS = 0.to(2)
  pure val PHASES = Set("idle", "reconciling", "reconciled", "active")
  pure val RECORDS = Set("none", "starting", "running", "ok", "cancelled", "not_started")
  pure val STATUSES = Set("ok", "cancelled", "not_started", "may_have_run")
  pure val CMDS =
    tuples(Set("run", "kill"), CALLS, 1.to(MAX_EPOCH), DRIVERS).map(t => { kind: t._1, call: t._2, calls: Set(), epoch: t._3, driver: t._4 })
      .union(tuples(CALLS.powerset(), 1.to(MAX_EPOCH), DRIVERS).map(t => { kind: "reconcile", call: "", calls: t._1, epoch: t._2, driver: t._3 }))

  val TypeOK = all {
    P::pending.in(DELIVERIES.powerset()),
    P::toAck.in(DELIVERIES.powerset()),
    P::acked.in(DELIVERIES.powerset()),
    P::sends.in(DELIVERIES.setOfMaps(0.to(2))),
    P::cancelSent.in(Bool),
    P::leaseEpoch.in(EPOCHS),
    P::leaseLive.in(Bool),
    P::drvEpoch.in(DRIVERS.setOfMaps(EPOCHS)),
    P::drvPhase.in(DRIVERS.setOfMaps(PHASES)),
    P::drvSent.in(DRIVERS.setOfMaps(CALLS.powerset())),
    P::drvKilled.in(DRIVERS.setOfMaps(CALLS.powerset())),
    P::drvMissing.in(DRIVERS.setOfMaps(CALLS.powerset())),
    P::inbox.in(CMDS.powerset()),
    P::busyCall.in(CALLS.union(Set(""))),
    P::busyEpoch.in(EPOCHS),
    P::newest.in(EPOCHS),
    P::records.in(CALLS.setOfMaps(RECORDS)),
    P::inputs.in(DELIVERIES.setOfMaps(0.to(1))),
    P::unseen.in(Bool),
    P::turns.in(TURNS),
    P::turnOver.in(Bool),
    P::cancelAsked.in(Bool),
    P::cancelledTurns.in(1.to(2).powerset()),
    P::planTurn.in(CALLS.setOfMaps(TURNS)),
    P::replyNo.in(CALLS.setOfMaps(0.to(2))),
    P::plannedBefore.in(CALLS.setOfMaps(CALLS.powerset())),
    P::doneBefore.in(CALLS.setOfMaps(CALLS.powerset())),
    P::plans.in(0.to(2)),
    P::startEpoch.in(CALLS.setOfMaps(EPOCHS)),
    P::startCancelled.in(CALLS.powerset()),
    P::results.in(CALLS.setOfMaps(0.to(1))),
    P::statuses.in(CALLS.setOfMaps(STATUSES.powerset())),
    P::unreachableSettled.in(CALLS.powerset()),
    P::maxEpoch.in(EPOCHS),
    P::unfenced.in(Bool),
    P::checkpointed.in(Bool),
    P::coveredReplies.in(CALLS.powerset()),
    P::coveredResults.in(CALLS.powerset()),
    P::crashes.in(0.to(MAX_CRASHES)),
    P::reconciledAt.in(CALLS.setOfMaps(EPOCHS)),
    P::starts.in(CALLS.setOfMaps(0.to(1))),
    P::startedAfterOutcome.in(Bool),
    P::startedAfterNewer.in(Bool),
    P::startedAfterCancel.in(Bool),
    P::dupSeen.in(DELIVERIES.powerset()),
    P::pendingStops.in(P::REQUESTS.powerset()),
    P::stopCount.in(0.to(2)),
    P::waitingInputs.in(DELIVERIES.powerset()),
    P::stopInputs.in(DELIVERIES.powerset()),
    P::settlingInputs.in(DELIVERIES.powerset()),
    P::settledInputs.in(DELIVERIES.powerset()),
    P::consumedInputs.in(DELIVERIES.powerset()),
    P::retryNeeded.in(Bool),
    P::refusedBefore.in(Bool),
    P::completedAfterRefusal.in(Bool),
    P::stoppedOnce.in(Bool),
    P::continuedAfterCompletion.in(Bool),
    P::badTurnAfterCut.in(Bool),
    P::stopCut.in(0.to(2)),
    P::childrenDone.in(Bool),
    P::completing.in(Bool),
    P::currentInc.in(INCS),
    P::gen.in(INCS.setOfMaps(0.to(CALLS.size() + MAX_CRASHES))),
    P::reaperAlive.in(INCS.setOfMaps(Bool)),
    P::lastStart.in(INCS.setOfMaps(0.to(2))),
    P::usedGenerations.in(GEN_RECORDS.powerset()),
    P::lost.in(GEN_RECORDS.powerset()),
    P::reportsSent.in(REPORTS.powerset()), P::reportsDelivered.in(REPORTS.powerset()),
    P::fenced.in(INCS.powerset()),
    P::callInc.in(CALLS.setOfMaps(0.to(MAX_CRASHES + 1))),
    P::callGeneration.in(CALLS.setOfMaps(0.to(CALLS.size() + MAX_CRASHES))),
    P::callInstance.in(CALLS.setOfMaps(0.to(3))), P::physicalLive.in(PROCESSES.powerset()),
    P::instance.in(INCS.setOfMaps(INSTANCES)), P::retired.in(INCS.powerset()),
    P::retirements.in(CGROUP_REPORTS.powerset()),
    // The log's sequence and the per-generation starts read from it.
    P::rowSeq.in(ROWS), P::genStarts.in(START_MARKS.powerset()),
    P::ticketEvents.forall(e => e.ticket.in(PROCESSES) and e.seq.in(ROWS) and e.leaf.in(0.to(4)) and
      e.kind.in(Set("reserved", "handoff", "discharged", "revoked", "exec_failed"))),
    P::reaperDrains.forall(d => d.report.in(REPORTS) and d.covers.in(ROWS)),
    P::drainedGenerations.in(GEN_RECORDS.powerset()),
    P::cgroupKilled.in(CGROUP_REPORTS.powerset()), P::cgroupEmpty.in(CGROUP_REPORTS.powerset()),
    P::cgroupSent.in(CGROUP_REPORTS.powerset()), P::cgroupAccepted.in(CGROUP_REPORTS.powerset()),
    P::badStopComplete.in(Bool), P::badRetiredStart.in(Bool),
    P::stopCancelledTurns.in(1.to(2).powerset()), P::completedWithFence.in(Bool),
    P::fenceClosedCalls.in(CALLS.powerset()), P::oldReportRedelivered.in(Bool),
    P::sentAttempts.in(P::MODEL_ATTEMPTS.powerset()), P::pendingAttempts.in(P::MODEL_ATTEMPTS.powerset()),
    P::modelCharges.in(MODEL_CHARGES.powerset()), P::badModelAfterStop.in(Bool),
    P::reservedLaunch.in(PROCESSES.powerset()), P::claimedLaunch.in(PROCESSES.powerset()),
    P::keptProofs.in(PROCESSES.powerset()),
    P::closedLaunch.in(PROCESSES.powerset()), P::dupLaunch.in(PROCESSES.powerset()),
    P::badLaunch.in(Bool), P::badDrain.in(Bool), P::drainIssued.in(CGROUP_REPORTS.powerset()),
    P::lastReserve.in(INCS.setOfMaps(0.to(2))), P::drainCovers.in(INCS.setOfMaps(0.to(2))),
    P::settledThrough.in(INCS.setOfMaps(0.to(2))),
    P::settledBasis.in(INCS.setOfMaps(Set("", "generations", "session_cgroup"))),
    P::pendingDeath.in(DEATHS.powerset()),
  }

  // Each turn starts on an input no earlier turn saw, and each counted reply plans calls of its
  // own, so turns and plans stay within TypeOK's ranges under every step.
  val Bounds = all {
    P::turns + (if (P::unseen or P::settlingInputs != Set()) 1 else 0) <= DELIVERIES.filter(u => P::inputs.get(u) == 1).size(),
    P::plans <= CALLS.filter(c => P::planned(c)).size(),
  }

  val IndInv = TypeOK and Bounds and P::Inv

  // CI checks preservation on these disjoint disjunctions. steps-agree.sh checks that
  // their union is exactly stepOnce; the unsplit proof and TLC still take step.
  action proofAssume = IndInv
  action proofGateway = any { P::gatewayStep, P::expireOrphan }
  action proofDriverLog =
    nondet d = DRIVERS.oneOf()
    any {
      P::markMayHaveRun(d),
      P::startTurn(d),
      P::reply(d),
      P::applyCancel(d),
      P::compact(d),
    }
  action proofDriverLease =
    nondet d = DRIVERS.oneOf()
    any {
      P::acquire(d),
      nondet c = CALLS.oneOf()
      any { P::sendRun(d, c), P::sendKill(d, c), P::settleLostRun(d, c) },
      P::resendReconcile(d),
      P::driverFenced(d),
    }
  action proofExecutor = any { P::executorStep }
  action proofFaults = any { P::gwCrash, P::driverFault, P::machineLost, P::toolwrapFault }
  action proofCrash = any { P::exCrash, P::runCrash }
  action proofStop = any { P::stopStep, P::reaperStep, P::modelStep }
  action proofLaunch = any { P::launchStep }
}
