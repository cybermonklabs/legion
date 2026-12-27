// The safety properties of the suspend mark, each a pure definition over a state that its caller
// passes, and the safety properties of the claims, the lease and CONTROL at each durable state that a
// minute pass went through.
module lease_mark_safety {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_mark_log.* from "./lease_mark_log"
  import lease_marks.* from "./lease_marks"
  import lease_control_state.* from "./lease_control_state"
  import lease_safety.* from "./lease_safety"

  // A write of the mark changes no lease. While the mark stands, only another session's hard claim
  // takes the role from its holder; once it is ended or absent, the presence rules judge the holder.
  pure def suspendMarkClaimsAt(at: Now): bool = {
    val e = at.replicas.marks.last
    val l = at.lease
    val took = l.holder != e.holder or l.process != e.process
    val claimed = e.kind == "markClaim"
    val other = e.holder != "" and e.who != e.holder
    all {
      Set("markApply", "markRewrite", "markEnd", "markAbsent").contains(e.kind) implies (l.pair == e.pair and l.holder == e.holder and l.rev == e.revision),
      (claimed and other and e.holder == "s1" and e.owner.state == "standing" and took) implies e.mode == "hard",
      (e.kind == "markReap" and e.holder == "s1" and e.owner.state == "standing") implies not(took),
      (claimed and other and e.mode == "soft" and markClear(e.owner) and e.read.state != "unknown") implies e.result == (if (presenceLive(e.presence)) "held" else "granted"),
      (e.kind == "markReap" and markClear(e.owner) and e.read.state != "unknown" and e.holder != "") implies e.result == (if (Set("missing", "gone").contains(e.presence)) "released" else e.result),
      (claimed and e.holder == e.who and e.process == e.requestedProcess) implies (e.result == "granted" and l.pair == e.pair),
      (e.kind == "markRelease" or (claimed and took)) implies l.pair == { ...e.pair, count: e.pair.count + 1 },
    }
  }

  // A wake names a message in the project set of the mark it is for, and a message is woken for at
  // most once per mark, however often that mark is written again.
  pure def suspendMarkWakesAt(at: Now): bool = {
    val m = at.replicas.marks
    all {
      m.wakes.forall(w => m.mail.get(w.pub).project == w.project),
      m.wakes.forall(w => m.wakes.filter(v => v.pub == w.pub and v.binding == w.binding and v.n == w.n).size() <= 1),
      m.wakes.forall(w => {
        val current = m.log.owner
        val old = m.previous
        if (w.binding == current.binding and w.n == current.n) current.projects.contains(w.project)
        else if (w.binding == old.binding and w.n == old.n) old.projects.contains(w.project)
        else true
      }),
    }
  }

  // "None waits" is answered only on a read at or above its own fresh fence, with no message stored
  // before the mark still waiting.
  pure def P0At(at: Now): bool = {
    val e = at.replicas.marks.last
    e.kind != "noneWaits" or e.result != "none" or all { e.preMark == Set(), e.fresh, e.upTo >= e.fence }
  }

  // A message becomes stored with its wake when the mark that the store read stands for its project.
  pure def P1aAt(at: Now): bool = {
    val e = at.replicas.marks.last
    e.kind != "markStored" or e.holder != "s1" or e.storeMark.state != "standing" or not(e.storeMark.projects.contains(e.project))
      or woke(at.replicas.marks, obligation(e.pub, e.storeMark))
  }

  // Whether the last step was a soft claim, a reap or a gone answer that takes the role.
  pure def markTakes(at: Now): bool = {
    val e = at.replicas.marks.last
    if (e.kind == "markClaim") e.mode == "soft" and e.who != e.holder and at.lease.holder != e.holder
    else if (e.kind == "markReap") at.lease.holder != e.holder
    else e.kind == "markGone" and e.result == "gone"
  }

  // No soft claim, reap or gone answer passes over a mark that was applied before it.
  pure def P2At(at: Now): bool = {
    val e = at.replicas.marks.last
    not(markTakes(at) and e.holder == "s1" and e.owner.state == "standing" and e.owner.applied <= at.replicas.marks.phase)
  }

  // A soft claim, reap or gone answer rests on a fence that its own read put and that landed.
  pure def P4At(at: Now): bool = markTakes(at) implies {
    val read = at.replicas.marks.last.read
    read.landed and read.mode == "fresh" and read.fence > 0 and read.upTo >= read.fence and read.state != "unknown"
  }

  // The lease state at w. Of a replica's views, a witness keeps the three that the properties read.
  pure def witnessedAt(w: PassWitness): Now = {
    lease: w.lease, bucket: w.bucket, mailbox: w.mailbox, world: w.world, ledger: w.ledger, outcome: w.outcome, forward: w.forward,
    replicas: { ...IDLE, serving: w.serving, recovering: w.recovering, scan: { ...NO_SCAN, target: w.scanTarget } },
  }

  // The safety properties of the claims, the lease and CONTROL. A minute pass changes neither the
  // claims' variables nor the CONTROL state, so those are read as they stand.
  def roleSafeAt(at: Now): bool = all {
    claimsNoFormerHolderAfterTheNewHoldersFirstCommit(committed),
    claimsNoFormerHolderAtAnEnvoyRouteAfterTheAnswer(routeCommits),
    claimsEpochNeverRepeatsOrFalls(given, phase, store),
    leaseEpochNeverRepeatsOrFalls(at),
    firstLeaseExceedsLegacy(at, given),
    oneServingSide(at),
    formerHolderNeverMovesProgress(at),
    progressOnlyForSeenProjects(at),
    oneDecisionPerMessage(at),
    everyDecisionReachesSender(at),
    toldDecisionNeverMadeAgain(at),
    answeredWritesSurvive(at),
    staleWritesMissCurrentGeneration(at),
    servesOnlyACompleteGeneration(at),
    noCreditPastUndecidedCopy(at),
    noExpiryPastUndecidedCopy(at),
    handledRisesOnlyByReceipt(at),
    gapsKeepDurableEvidence(at),
    protectedOriginalsKept(at),
    lossMarkersUseCurrentCoordinates(at),
    gapBeforeLaterMail(at),
    decidedCopyNeverData(at),
    everyRetainedCopyHasRecord(at),
    hostSeesWidenedCoverage(at),
    retentionStaysBounded(at),
    continuationCompletesWithinItsPages(at),
    sendAnswerIsStored(at),
    refusalPassesOnlyAfterDeadLetter(at),
    refusalEarnsNoCredit(at),
    noAuthorityAfterExpiry(at),
    knownUnreadIsTrue(at),
    exposureCoversLiveAttempts(at),
    cancellationProvesNoAttempt(at),
    cancelledNeverAdmitted(at),
    validClaimAuthorized(at),
    noticeKeepsFrozenReadState(at),
    activationGrantsNothingUntilCommit(at),
    forwardRecordIsExact(at),
    controlActsAtMostOnceAt(controls),
    controlClaimsHaveOneWinnerAt(controls),
    controlKnownResultReplaysAt(controls, at.world.object.generation),
    controlUncertainNeverRunsAgainAt(controls, at.world.object.generation),
    controlOnlyTheWinnerResolvesAt(controls, at.world.object.generation),
    controlReuseHasNoEffectAt(controls, at.world.object.generation),
    controlNoStartUnderActivationAt(controls),
    controlHeadCountsOperationsAt(controls, at.world.object.generation),
    controlMoveDecidesEachOpenIdAt(controls, at.world.object.generation),
    controlClosesWhatItDecidedAt(controls, at.world.object.generation),
  }

  // The role is safe at the state at, and at each durable state that the minute pass behind it went
  // through, all in at's generation.
  def minutePassSafetyAt(at: Now): bool = roleSafeAt(at) and at.replicas.marks.witness.indices().forall(i => {
    val w = at.replicas.marks.witness[i]
    w.world.object.generation == at.world.object.generation and roleSafeAt(witnessedAt(w))
  })
}
