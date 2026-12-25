// -*- mode: Bluespec; -*-
/// Scripted runs of mark_protocol at the cap of 1: the paths that the reviews, the role service's part, the contract
/// (v84) and INFRA-7055's mechanism version 12 ask for, each ending in the state it must reach, and every round-3 trace
/// replayed on the mechanism. Each run names the invariants it holds to.
module mark_protocol_test {
  import mark_protocol(CAP = 1).* from "./mark_protocol"

  /// S's first context and T's name their owners.
  action start = initWith(List("oT"))
  /// M2: the role service's "none waits" answer for s, every read in order: mark and order, leases, mark again, the
  /// flags, open keys, stored messages, then the answer.
  action noneWaits(s: str): bool =
    rsNwStart(s).then(rsNwLeases(s)).then(rsNwMark2(s)).then(rsNwFlags(s)).then(rsNwOpen(s)).then(rsNwStored(s)).then(rsNwAnswer(s))
  /// M1.4 and M3.1: an attempt of replica rep admits send id under a standing mark whose flag the lease already holds.
  action admit(rep: int, id: int): bool =
    rsLeaseRead(rep, id).then(rsMarkRead(rep, id)).then(rsLimitRead(rep, id)).then(rsName(rep, id))
      .then(rsChargeBatch(rep, id)).then(rsStoreCopy(rep, id)).then(rsSettle(rep, id))
  /// M1.2 and M1.4: an attempt finds no standing mark of the holder and stores the send as today.
  action asToday(rep: int, id: int): bool =
    rsLeaseRead(rep, id).then(rsMarkRead(rep, id)).then(rsToday(rep, id)).then(rsStoreToday(rep, id)).then(rsSettle(rep, id))

  /// S's owner marks S: fan-out reads the count key, counts the record by compare-and-set and creates it; the role
  /// service answers "none waits", writing the flag on both of S's leases, and the owner freezes the agent.
  run markS = start
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(rsObserve("S")).then(noneWaits("S")).then(ownerFreeze("S"))
    .expect(rec("S").standing and st.count == 1 and ow.phase.get("S") == "suspended"
      and lease("r1").flag.has and lease("r2").flag.has and allInvariants)

  /// Row 8 and M3.1: a role message to r1, which S holds, commits its record and open key, is named (S, m), charged,
  /// stored and settled; the store under the charge stores the wake (M3.4).
  run storeMarkedRoleMail = markS
    .then(roleSend("r1")).then(admit(1, 1))
    .expect(lim("S").charges == Set(1) and rmsgOf(1).under == "S" and admOf(1).state == "stored" and not(admOf(1).open)
      and st.wake.get("S") and allInvariants)

  /// The removal of S's ended record: the batch moves it to removing, the guard finds limit.S not listed, fan-out reads
  /// the count key, deletes by compare-and-set, then the record.
  action removeS = fanRemoveStart("S").then(fanRemoveCount("S")).then(fanCountWrite("p1")).then(fanRemoveFinish("p1"))

  /// End (a): the owner resumes, the role service turns S's flags into anchors at the end's time and takes the end,
  /// and the record goes.
  run resumeFreesTest = markS
    .then(ownerResume("S")).then(fanApplyEnd("oS", "S"))
    .then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S")).then(removeS)
    .expect(freedAfterResume and not(rec("S").has) and st.count == 0 and not(lease("r1").flag.has) and lease("r1").anchor.get("pa") == 0
      and allInvariants)

  /// Case (5) and INFRA-6722's point 3: a deleted session that never comes back keeps its record while its role
  /// message waits, and frees it once the next holder receives that message and the owed key write releases the charge.
  run deletedFreesOnceRoleMailReceivedTest = storeMarkedRoleMail
    .then(ownerDelete("S")).then(fanApplyEnd("oS", "S")).then(fanBC("S"))
    .then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S"))
    .expect(rec("S").has and st.holder.get("r1") == "" and bEndWhileMailWaits and recordKeepsItsMail and allInvariants)
    .then(softClaim("r1", "T")).then(rsReceive(1)).then(rsOwed(1)).then(fanDropLimit("S")).then(removeS)
    .expect(deletedFreesAfterRoleMail and not(rec("S").has) and st.count == 0 and allInvariants)

  /// The same session frees once its role message expires, 72 hours after the release's anchor.
  run deletedFreesOnceRoleMailExpiresTest = storeMarkedRoleMail
    .then(ownerDelete("S")).then(fanApplyEnd("oS", "S")).then(fanBC("S"))
    .then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S"))
    .then(tick).then(tick).then(rsExpireRead(1)).then(rsExpireCommit(1)).then(rsOwed(1)).then(fanDropLimit("S")).then(removeS)
    .expect(not(rec("S").has) and roleExpiryAfterAppliedEnd and flaggedMailKept and allInvariants)

  /// Row 3: a session that holds no role gets taken.<sid> in the same step as its empty apply, so its record goes.
  run rolelessFreesTest = start
    .then(hardClaim("r1", "T")).then(hardClaim("r2", "T"))
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(rsObserve("S")).then(noneWaits("S")).then(ownerFreeze("S"))
    .then(ownerResume("S")).then(fanApplyEnd("oS", "S"))
    .then(rsObserve("S")).then(rsApply("S")).then(removeS)
    .expect(freedWithoutRoles and not(rec("S").has) and allInvariants)

  /// The role part's trace: T's hard claim between the store of m and its receipt keeps m's charge, and turns the
  /// flag into an anchor at the claim's time (M4.2).
  run hardClaimKeepsChargeTest = storeMarkedRoleMail
    .then(hardClaim("r1", "T"))
    .expect(claimWhileMailWaits and chargeHeld and rec("S").standing and lim("S").charges.contains(1)
      and not(lease("r1").flag.has) and lease("r1").anchor.get("pa") == 0 and allInvariants)
    .then(rsReceive(1)).then(rsOwed(1))
    .expect(lim("S").charges == Set() and lim("S").has and allInvariants)

  /// The role part's trace: a restart between applying an end and putting taken.<sid>.
  run restartBetweenApplyAndTakenTest = markS
    .then(ownerDelete("S")).then(fanApplyEnd("oS", "S")).then(fanBC("S"))
    .then(rsObserve("S")).then(rsApply("S")).then(rsCrash).then(rsStart)
    .expect(restartBeforeTaken and not(st.taken.get("S").has))
    .then(rsApply("S"))
    .expect(st.taken.get("S") == { has: true, n: 1 })
    .then(removeS)
    .expect(not(rec("S").has) and takenAfterApplied and allInvariants)

  /// The role part's trace and ac61b881's minor point: a send races fan-out's write of limit.<sid>; its charge batch at
  /// the revision it read is refused, and the attempt starts again from the record.
  run sendRacesFanoutTest = markS
    .then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1)).then(rsLimitRead(1, 1)).then(rsName(1, 1))
    .then(sendMsg("S")).then(fanRead("p1"))
    .expect(lim("S").units == 1)
    .then(rsChargeBatch(1, 1))
    .expect(sendRacedFanout and workOf(1, 1).phase == "rec")
    .then(rsRecRead(1, 1)).then(rsResume(1, 1)).then(rsLimitRead(1, 1)).then(rsName(1, 1)).then(rsChargeBatch(1, 1))
    .then(rsStoreCopy(1, 1)).then(rsSettle(1, 1))
    .expect(limitCountsCopies and lim("S").units == 1 and lim("S").charges == Set(1) and allInvariants)

  /// Case (7): an operator puts the end of a mark whose owner is gone early in a fan-out stop longer than the
  /// stream's age; the end takes effect when fan-out starts, and the record goes.
  run longStopOperatorEndTest = markS
    .then(fanStop("p1")).then(ownerGone("S"))
    .then(operatorReadWith("S", false, false)).then(operatorWrite("S"))
    .then(tick).then(tick).then(tick).then(fanStart("p1")).then(fanApplyEnd("oS", "S"))
    .expect(longStopEndApplied and rec("S").endKind == "b")
    .then(fanBC("S")).then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S")).then(removeS)
    .expect(operatorEndApplied and not(rec("S").has) and allInvariants)

  /// Row 3: a lagging direct get gives the operator an old revision of the owner's end key; its write is
  /// refused, it reads again, and its end takes effect.
  run operatorStaleReadTest = start
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(ownerAbandon("S")).then(fanApplyEnd("oS", "S"))
    .then(ownerSuspend("S")).then(fanRead("p1")).then(rsObserve("S")).then(noneWaits("S"))
    .then(ownerFreeze("S"))
    .then(ownerGone("S")).then(operatorReadWith("S", false, true)).then(operatorWrite("S"))
    .expect(act.name == "operatorReadAgain" and rec("S").standing)
    .then(operatorReadWith("S", false, false)).then(operatorWrite("S")).then(fanApplyEnd("oS", "S"))
    .expect(rec("S").endKind == "b" and rec("S").endBy == "operator" and rec("S").n == 2 and allInvariants)

  /// Row 3: an end seen before its mark is held, never answered stale; its mark takes no record.
  run endBeforeMarkHeldTest = start
    .then(ownerSuspend("S")).then(ownerAbandon("S")).then(fanRead("p1"))
    .expect(heldEndTakesNoRecord and not(rec("S").has) and not(fo.cread.get("p1").has) and st.count == 0
      and noEndLost and allInvariants)

  /// Row 3: an end under another owner's token changes nothing, and goes once the stream's age has passed.
  run foreignEndIgnoredTest = markS
    .then(foreignEndWith("S", 1))
    .expect(not(gApplyEnd("oT", "S")) and rec("S").standing and allInvariants)
    .then(tick).then(tick).then(fanDropEnd("oT", "S"))
    .expect(not(st.ends.get(("oT", "S")).has) and rec("S").standing and allInvariants)

  /// Row 3: a first mark from another owner creates nothing and is refused, "not the session's owner"; the
  /// session's own owner then marks it.
  run foreignMarkRefusedTest = start
    .then(foreignMarkWith("S", 1)).then(fanRead("p1"))
    .expect(foreignMarkRefused and not(rec("S").has) and not(fo.cread.get("p1").has) and st.count == 0 and allInvariants)
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .expect(rec("S").owner == "oS" and recordOwnerIsSessionOwner and allInvariants)

  /// Row 3: a session whose creation record names no owner gets no record, and its owner's mark is refused.
  run noOwnerRecordRefusedTest = initWith(List("-"))
    .then(ownerSuspend("T")).then(fanRead("p2"))
    .expect(st.ans.get("T").kind == "notOwner" and not(fo.cread.get("p2").has) and not(rec("T").has) and allInvariants)

  /// Row 3: a session with no context gets no record.
  run noContextRefusedTest = initWith(List())
    .then(ownerSuspend("T")).then(fanRead("p2"))
    .expect(st.ans.get("T").kind == "notOwner" and not(fo.cread.get("p2").has) and not(rec("T").has) and allInvariants)

  /// Row 3: a session whose two contexts name different owners gets no record.
  run disagreeingContextsRefusedTest = start
    .then(contextCreatedWith("T", "oS")).then(ownerSuspend("T")).then(fanRead("p2"))
    .expect(st.ans.get("T").kind == "notOwner" and not(fo.cread.get("p2").has) and not(rec("T").has) and allInvariants)

  /// Fix R2-G2: the owner's mark is refused before T's first creation record exists; a copy of it reaches
  /// fan-out after the record is written. The owner abandons on the refusal, so the copy meets the end.
  run refusalThenContextTest = initWith(List())
    .then(ownerSuspend("T")).then(ownerRepublish("T")).then(fanRead("p2"))
    .expect(st.ans.get("T").kind == "notOwner")
    .then(contextCreatedWith("T", "oT")).then(ownerOnRefusal("T")).then(fanRead("p2"))
    .expect(not(rec("T").has) and not(fo.cread.get("p2").has) and ow.phase.get("T") == "run" and allInvariants)

  /// Row 3 and M4.2: the end's time is when fan-out applies it. An end written early in a fan-out stop longer than the
  /// stream's age is applied at the start, and the end's anchor keeps the role message 72 hours from then.
  run roleDeadlineAfterLongStopTest = storeMarkedRoleMail
    .then(fanStop("p1")).then(ownerResume("S"))
    .then(tick).then(tick).then(tick).then(fanStart("p1")).then(fanApplyEnd("oS", "S"))
    .then(rsObserve("S")).then(rsApply("S"))
    .expect(not(gRsExpireRead(1)) and lease("r1").anchor.get("pa") == 3 and roleExpiryAfterAppliedEnd and allInvariants)

  /// Row 3: a new mark takes the ended record again, and the slot count does not change.
  run retakeEndedRecordTest = markS
    .then(ownerResume("S")).then(fanApplyEnd("oS", "S")).then(ownerSuspend("S")).then(fanRead("p1"))
    .expect(retakenRecord and rec("S").standing and rec("S").n == 2 and st.count == 1 and allInvariants)

  /// Row 3 (F2): the owner abandons N=1 and then N=2 before fan-out reads either end. End 2 ends record 1 and
  /// sets its N to 2, mark 2 takes no record, taken.S names 2, and the record goes.
  run overwrittenEndTest = start
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(ownerAbandon("S")).then(ownerSuspend("S")).then(ownerAbandon("S")).then(fanRead("p1"))
    .expect(noEndLost and allInvariants)
    .then(fanApplyEnd("oS", "S"))
    .expect(not(rec("S").standing) and rec("S").n == 2 and rec("S").endN == 2 and st.count == 1 and allInvariants)
    .then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S")).then(removeS)
    .expect(not(rec("S").has) and allInvariants)

  /// Row 3 (F2): a mark at or below the N of its owner's ended record does not take it again.
  run olderMarkAnsweredEndedTest = start
    .then(ownerSuspend("S")).then(ownerRepublish("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(ownerAbandon("S")).then(fanApplyEnd("oS", "S")).then(fanRead("p1"))
    .expect(olderMarkAnsweredEnded and not(rec("S").standing) and allInvariants)

  /// Row 3 (F3): a retried mark still on the stream after the record went meets the kept end and takes no record.
  run staleRetryAfterRemovalTest = start
    .then(ownerSuspend("S")).then(ownerRepublish("S"))
    .then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1")).then(ownerAbandon("S")).then(fanApplyEnd("oS", "S"))
    .then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S")).then(removeS).then(fanRead("p1"))
    .expect(noEndLost and not(rec("S").has) and not(fo.cread.get("p1").has) and st.count == 0 and allInvariants)

  /// Row 3 (F3): an end above the record's N, held for a mark still on the stream, survives the record's removal.
  run higherEndAtRemovalTest = start
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(ownerAbandon("S")).then(fanApplyEnd("oS", "S"))
    .then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S"))
    .then(ownerSuspend("S")).then(ownerAbandon("S")).then(removeS).then(fanRead("p1"))
    .expect(noEndLost and not(rec("S").has) and not(fo.cread.get("p1").has) and st.count == 0 and allInvariants)

  /// Row 3 (F1): the mark's source ages out between the count and the create; the entry finishes from itself.
  run pendingCreateOutlivesSourceTest = start
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(ownerAbandon("S"))
    .then(tick).then(tick).then(fanCreate("p1")).then(fanApplyEnd("oS", "S"))
    .expect(rec("S").endKind == "a" and settledCountExact and countMatchesRecords and allInvariants)

  /// Row 3: two partitions race on the count key; the second compare-and-set fails, fan-out reads again and
  /// refuses at the cap.
  run countConflictTest = start
    .then(ownerSuspend("S")).then(ownerSuspend("T")).then(fanRead("p1")).then(fanRead("p2"))
    .then(fanCountWrite("p1")).then(fanCountWrite("p2"))
    .expect(countConflictRetried and st.count == 1 and countMatchesRecords)
    .then(fanRead("p2"))
    .expect(refusedAtCap and st.count == 1 and countMatchesRecords and countWithinCap and allInvariants)

  /// Row 8 (F4) and M3.2: a restart between the charge and the store leaves the record `accepting` and named; a pass
  /// resumes it, finds the mark still at m and the charge already on limit.S, and stores with no second charge.
  run restartBetweenChargeAndStoreTest = markS
    .then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1)).then(rsLimitRead(1, 1)).then(rsName(1, 1))
    .then(rsChargeBatch(1, 1)).then(rsCrash).then(rsStart)
    .expect(admOf(1).state == "accepting" and admOf(1).open and chargeHasRecord and lim("S").charges == Set(1))
    .then(rsPass(1, 1)).then(rsRecRead(1, 1)).then(rsResume(1, 1)).then(rsLimitRead(1, 1)).then(rsStoreCopy(1, 1)).then(rsSettle(1, 1))
    .expect(admOf(1).state == "stored" and lim("S").charges == Set(1) and chargeOnce and allInvariants)

  /// Row 8 (F4) and M3.3: a record that never stored its message is ended at 73 hours, owing its key write, and the
  /// owed write takes the charge out.
  run acceptingEndedAt73Test = markS
    .then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1)).then(rsLimitRead(1, 1)).then(rsName(1, 1))
    .then(rsChargeBatch(1, 1)).then(rsCrash).then(rsStart)
    .then(tick).then(tick).then(rsEndAccepting(1))
    .expect(admOf(1).state == "ended" and admOf(1).owes == "S" and chargeHasRecord)
    .then(rsOwed(1))
    .expect(lim("S").charges == Set() and owedKeyWritten and allInvariants)

  /// Row 8 (F4, INFRA-7055's point): an hour after the charge, the `accepting` record still holds it, since a pass may
  /// yet store the message; nothing releases it.
  run noWindowReleaseTest = markS
    .then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1)).then(rsLimitRead(1, 1)).then(rsName(1, 1))
    .then(rsChargeBatch(1, 1)).then(rsCrash).then(rsStart).then(tick)
    .expect(not(gRsOwed(1)))
    .then(rsPass(1, 1)).then(rsRecRead(1, 1)).then(rsResume(1, 1)).then(rsLimitRead(1, 1)).then(rsStoreCopy(1, 1)).then(rsSettle(1, 1))
    .expect(lim("S").charges == Set(1) and chargeHeld and allInvariants)

  /// Row 3 and M1: a send committed while S's mark stood is still undecided when the end is applied, so taken.S does not
  /// wait for it; its decision reads the lease and then mark.S ended and stores it as today, and the record goes.
  run chargeAfterEndTest = markS
    .then(roleSend("r1")).then(ownerResume("S")).then(fanApplyEnd("oS", "S")).then(rsObserve("S")).then(rsApply("S"))
    .expect(gRsTaken("S"))
    .then(asToday(1, 1))
    .expect(storedAsToday and admOf(1).state == "stored" and not(lim("S").has) and rmsgOf(1).under == "")
    .then(rsTaken("S")).then(removeS)
    .expect(not(rec("S").has) and recordKeepsItsMail and allInvariants)

  /// Row 3 and M3.2: the charge batch expects mark.S's last sequence. The mark ends between the read and the charge, so
  /// the batch is refused; the attempt reads the record again, finds its name with mark.S moved and no charge on
  /// limit.S, clears the name and decides afresh: today.
  run chargeBatchRefusedTest = markS
    .then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1)).then(rsLimitRead(1, 1)).then(rsName(1, 1))
    .then(ownerResume("S")).then(fanApplyEnd("oS", "S")).then(rsChargeBatch(1, 1))
    .expect(chargeBatchRefused and not(lim("S").has) and workOf(1, 1).phase == "rec")
    .then(rsRecRead(1, 1)).then(rsResume(1, 1)).then(rsResumeLimit(1, 1)).then(rsClear(1, 1)).then(asToday(1, 1))
    .expect(nameCleared and storedAsToday and rmsgOf(1).under == "" and allInvariants)

  /// Row 3: the batch commits while mark.S's last sequence is the standing record the role service read.
  run chargeBatchCommitsTest = storeMarkedRoleMail
    .expect(lim("S").charges == Set(1) and not(chargeBatchRefused) and allInvariants)

  /// Row 3: the removal batch's expectation of 0 on limit.S passes falsely (the section-9 read fault); the guard finds
  /// limit.S listed and readable and puts the record back in its ended state.
  run removalGuardTest = storeMarkedRoleMail
    .then(ownerDelete("S")).then(fanApplyEnd("oS", "S")).then(fanBC("S"))
    .then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S"))
    .expect(gRemoveReady("S") and lim("S").has and not(gRemoveStart("S")))
    .then(fanRemoveBatchFaulty("S")).then(fanRemoveGuardBack("S"))
    .expect(removeGuardCaught and rec("S").has and not(rec("S").removing) and recordKeepsItsMail and allInvariants)

  /// Item 3's two-replica schedule on the mechanism: taken.S is put, replica 2 commits a send to r1, fan-out's removal
  /// batch finds limit.S absent, replica 2's decision reads mark.S ended and stores it as today, and the record goes.
  run laggingReplicaTest = markS
    .then(ownerResume("S")).then(fanApplyEnd("oS", "S")).then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S"))
    .then(roleSendAt("r1", 2))
    .expect(admOf(1).state == "accepting" and admOf(1).open)
    .then(fanRemoveStart("S")).then(asToday(2, 1))
    .expect(storedAsToday and not(lim("S").has))
    .then(fanRemoveCount("S")).then(fanCountWrite("p1")).then(fanRemoveFinish("p1"))
    .expect(not(rec("S").has) and recordKeepsItsMail and allInvariants)

  /// Row 3 and row 15: R2-G5's schedule. The restore ends every connection; the role service starts after the store is
  /// back and reads every mark, so the send to S's role finds no mark and is stored as today with no charge.
  run restoreEndsServicesTest = start
    .then(takeBackup)
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1")).then(rsObserve("S"))
    .then(restore("T", "whole"))
    .expect(not(rs.up) and not(fo.cread.get("p1").has))
    .then(fanRebuild).then(rsStart).then(roleSend("r1")).then(asToday(1, 1))
    .expect(rmsgOf(1).under == "" and admOf(1).state == "stored" and not(lim("S").has) and allInvariants)

  /// M3.3: the message is received and the role service restarts before the owed key write; a pass writes it, and
  /// the record goes.
  run receiptCrashReleaseTest = storeMarkedRoleMail
    .then(ownerResume("S")).then(rsReceive(1)).then(rsCrash).then(rsStart)
    .expect(lim("S").charges == Set(1) and admOf(1).owes == "S" and chargeHasRecord)
    .then(rsOwed(1))
    .expect(receiptThenRelease and lim("S").charges == Set())
    .then(fanApplyEnd("oS", "S")).then(fanDropLimit("S")).then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S")).then(removeS)
    .expect(not(rec("S").has) and allInvariants)

  /// R3-H1's schedule on the mechanism (M3.2, H1-B): the charge lands, the role service restarts before the store, and
  /// S's owner resumes. The restarted pass resumes the named record, reads mark.S moved, reads limit.S and finds its own
  /// charge, so it stores under that charge and the record moves to `stored`.
  action chargeThenRestartEnded = markS
    .then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1)).then(rsLimitRead(1, 1)).then(rsName(1, 1))
    .then(rsChargeBatch(1, 1))
    .then(rsCrash)
    .then(ownerResume("S")).then(fanApplyEnd("oS", "S"))
    .then(rsStart).then(rsPass(1, 1)).then(rsRecRead(1, 1)).then(rsResume(1, 1)).then(rsResumeLimit(1, 1))
  run h1StoresUnderChargeTest = chargeThenRestartEnded
    .expect(workOf(1, 1).phase == "store" and admOf(1).state == "accepting" and lim("S").charges == Set(1))
    .then(rsStoreCopy(1, 1)).then(rsSettle(1, 1))
    .expect(storedUnderExistingCharge and admOf(1).state == "stored" and rmsgOf(1).under == "S" and lim("S").charges == Set(1)
      and chargeHasRecord and chargeOnce and not(storedAsToday) and allInvariants)
    .then(rsApply("S")).then(rsReceive(1)).then(rsOwed(1)).then(rsTaken("S")).then(fanDropLimit("S")).then(removeS)
    .expect(not(rec("S").has) and st.count == 0 and chargeOnce and allInvariants)

  /// R3-H1 on the mechanism, nobody receives the message: the slot stays held until it expires, 72 hours after the
  /// end's anchor, and then the record and slot go.
  run h1ExpiryFreesTest = chargeThenRestartEnded
    .then(rsStoreCopy(1, 1)).then(rsSettle(1, 1)).then(rsApply("S")).then(rsTaken("S"))
    .expect(rec("S").has and not(gRemoveStart("S")) and st.count == 1 and lease("r1").anchor.get("pa") == 0)
    .then(tick)
    .expect(not(gRsExpireRead(1)) and rec("S").has)
    .then(tick).then(rsExpireRead(1)).then(rsExpireCommit(1)).then(rsOwed(1)).then(fanDropLimit("S")).then(removeS)
    .expect(not(rec("S").has) and st.count == 0 and chargeOnce and roleExpiryAfterAppliedEnd and allInvariants)

  /// Main's question for R3-H1, on the mechanism: after the restart, S's mark ends and a second mark stands before the
  /// pass. The pass finds mark.S at a new sequence and its charge on limit.S, and stores under that charge: no second
  /// charge.
  run secondMarkReusesChargeTest = markS
    .then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1)).then(rsLimitRead(1, 1)).then(rsName(1, 1))
    .then(rsChargeBatch(1, 1)).then(rsCrash)
    .then(ownerResume("S")).then(fanApplyEnd("oS", "S")).then(ownerSuspend("S")).then(fanRead("p1"))
    .expect(rec("S").standing and rec("S").n == 2 and st.count == 1)
    .then(rsStart).then(rsPass(1, 1)).then(rsRecRead(1, 1)).then(rsResume(1, 1)).then(rsResumeLimit(1, 1))
    .then(rsStoreCopy(1, 1)).then(rsSettle(1, 1))
    .expect(rmsgOf(1).under == "S" and admOf(1).state == "stored" and lim("S").charges == Set(1) and chargeOnce and allInvariants)

  /// H1-B's window (round 3) on the mechanism: between the resumed pass's decision to store under the charge and the
  /// store, S's owner marks S again and the mark takes the record; the "none waits" reads find record 1's open key, so
  /// the role service answers that mail waits and the owner cannot freeze S. After the store, the flag written for the
  /// new mark keeps the message past 72 hours.
  run h1bWindowClosedTest = chargeThenRestartEnded
    .then(ownerSuspend("S")).then(fanRead("p1")).then(rsObserve("S")).then(noneWaits("S"))
    .expect(openKeyFound and st.rans.get("S").has and not(st.rans.get("S").none) and not(gFreeze("S")))
    .then(rsStoreCopy(1, 1)).then(rsSettle(1, 1))
    .then(tick).then(tick)
    .expect(lease("r1").flag.has and not(gRsExpireRead(1)) and roleMailKeptWhileMarked and allInvariants)

  /// R3-H2's flip-back: an operator's (b) for oS's mark deletes S's copy on context 1 and retires it; the context id is
  /// registered again under oS with a higher sequence and gets a copy; fan-out restarts and reads end.> again. The
  /// replay touches only contexts at or below the sequence that the end's first application stored.
  action flipBack = markS
    .then(sendMsg("S")).then(fanRead("p1"))
    .expect(st.copies.exists(c => c.sid == "S" and c.never and c.cseq == 1))
    .then(ownerGone("S")).then(operatorReadWith("S", false, false)).then(operatorWrite("S"))
    .then(fanApplyEnd("oS", "S")).then(fanBC("S"))
    .expect(rec("S").fenceSeq == st.cseq and not(st.copies.exists(c => c.sid == "S" and not(c.gap)))
      and not(st.ctxs.get("S")[0].live))
    .then(contextRecreatedWith("S", 0, "oS"))
    .expect(st.ctxs.get("S")[0].live and st.ctxs.get("S")[0].seq > rec("S").fenceSeq)
  run flipBackKeepsNewContextTest = flipBack
    .then(sendMsg("S")).then(fanRead("p1"))
    .expect(st.copies.exists(c => c.sid == "S" and not(c.gap) and c.cseq == st.ctxs.get("S")[0].seq))
    .then(fanStop("p1")).then(fanStart("p1")).then(fanReplayEnd("oS", "S"))
    .expect(flipBackKept and cleanupKeepsNewContexts and st.ctxs.get("S")[0].live
      and st.copies.exists(c => c.sid == "S" and not(c.gap) and c.cseq == st.ctxs.get("S")[0].seq) and allInvariants)

  /// R3-H2 where a newer mark has taken the record: the replay of the old (b) end, fenced by the sequence the record
  /// kept through the retake, leaves the new context's copy and its count alone.
  run flipBackNewerMarkTest = markS
    .then(ownerDelete("S")).then(fanApplyEnd("oS", "S")).then(fanBC("S"))
    .then(contextRecreatedWith("S", 0, "oS")).then(sessionReturns("S"))
    .then(ownerSuspend("S")).then(fanRead("p1"))
    .expect(rec("S").standing and rec("S").n == 2 and rec("S").fenceOwner == "oS" and rec("S").fenceN == 1)
    .then(sendMsg("S")).then(fanRead("p1"))
    .expect(lim("S").units == 1 and st.copies.exists(c => c.sid == "S" and c.never and c.cseq == st.ctxs.get("S")[0].seq))
    .then(fanStop("p1")).then(fanStart("p1")).then(fanReplayEnd("oS", "S"))
    .expect(flipBackKept and cleanupKeepsNewContexts and lim("S").units == 1 and rec("S").standing
      and st.copies.exists(c => c.sid == "S" and c.never) and allInvariants)

  /// R3-H2 and a restore: the restore brings the creation records back under a new identity, so the cleanup touches no
  /// context; fan-out's 72-hour absence retirement covers the context, and T's record and slot go.
  action restoredBeforeCleanup = start
    .then(ownerSuspend("T")).then(fanRead("p2")).then(fanCountWrite("p2")).then(fanCreate("p2"))
    .then(sendMsg("T")).then(fanRead("p2"))
    .then(ownerDelete("T")).then(fanApplyEnd("oT", "T"))
    .then(takeBackup).then(restore("S", "whole"))
    .then(fanRebuild).then(fanBC("T"))
  action freeT = fanDropLimit("T").then(fanRemoveStart("T")).then(fanRemoveCount("T")).then(fanCountWrite("p2"))
    .then(fanRemoveFinish("p2"))
  run restoreAbsenceRetireTest = restoredBeforeCleanup
    .expect(st.copies.exists(c => c.sid == "T" and c.never) and rec("T").deletesDone and absenceDue("T") and not(gAbsenceRetire("T")))
    .then(rsStart).then(rsApply("T")).then(tick).then(tick)
    .then(fanAbsenceRetire("T"))
    .expect(absenceRetiredOutsideFence and not(st.copies.exists(c => c.sid == "T" and c.never)) and lim("T").units == 0
      and not(st.ctxs.get("T")[0].live) and allInvariants)
    .then(freeT)
    .expect(not(rec("T").has) and st.count == 0 and st.slots.get("T") == 0 and allInvariants)

  /// The 48-step trace that cap-1 seed 2 found in round 3 (R3-H2 as first given), step for step, with each role-service
  /// step replaced by the mechanism's steps for it: the two sends are stored as today, the "none waits" reads start
  /// and the restart drops them, and the expiries read the lease and commit. The restore brings message 1's copy back
  /// with the streams, so it expires a second time. The absence retirement frees T's copy, record and slot.
  action seed2Trace = initWith(List("oT"))
    .then(ownerSuspend("T")).then(fanRead("p2")).then(roleSend("r1")).then(roleSendAt("r2", 2)).then(tick)
    .then(asToday(1, 1)).then(ownerDelete("S")).then(fanCountWrite("p2")).then(asToday(2, 2))
    .then(fanCreate("p2")).then(rsObserve("T")).then(fanStop("p1")).then(ownerRepublish("T")).then(sendMsg("T"))
    .then(fanStart("p1")).then(fanRead("p2")).then(sendMsg("T")).then(ownerRepublish("T")).then(rsNwStart("T"))
    .then(ownerDelete("T")).then(rsCrash).then(sendMsg("S")).then(rsStart).then(fanRead("p2")).then(fanRead("p1"))
    .then(fanApplyEnd("oT", "T")).then(sendMsg("S")).then(fanRead("p1")).then(ownerWoken("T")).then(tick).then(tick)
    .then(takeBackup).then(rsExpireRead(1)).then(rsExpireCommit(1)).then(fanRead("p2")).then(restore("T", "whole")).then(sendMsg("S"))
    .then(ownerRewrite("S")).then(fanRebuild).then(rsStart).then(fanReplayEnd("oT", "T")).then(rsExpireRead(1)).then(rsExpireCommit(1))
    .then(fanRead("p2")).then(rsExpireRead(2)).then(rsExpireCommit(2)).then(rsApply("T")).then(fanBC("T")).then(fanRead("p2"))
    .then(sessionReturns("S")).then(fanRead("p1"))
  run seed2TraceFreesTest = seed2Trace
    .expect(rec("T").has and rec("T").deletesDone and st.copies.exists(c => c.sid == "T" and c.never) and st.count == 1)
    .then(fanAbsenceRetire("T"))
    .expect(not(st.copies.exists(c => c.sid == "T" and c.never)))
    .then(freeT)
    .expect(not(rec("T").has) and st.count == 0 and st.slots.get("T") == 0 and allInvariants)

  /// R3-H2's flip-back with the session present: a present context is never absence-retired.
  run flipBackPresentNotRetiredTest = markS
    .then(ownerDelete("S")).then(fanApplyEnd("oS", "S")).then(fanBC("S"))
    .then(contextRecreatedWith("S", 0, "oS")).then(sessionReturns("S"))
    .then(sendMsg("S")).then(fanRead("p1"))
    .then(fanStop("p1")).then(fanStart("p1")).then(fanReplayEnd("oS", "S"))
    .expect(flipBackKept and cleanupKeepsNewContexts)
    .then(tick).then(tick).then(tick)
    .expect(st.ctxs.get("S")[0].live and absenceDue("S") == false and not(gAbsenceRetire("S")) and allInvariants)

  /// R3-H3 on the mechanism: a second replica, whose watch has not delivered mark.S's creation, takes a send to r1
  /// after S's owner froze S. Its decision reads the lease and then mark.S at the leader, finds the mark standing and
  /// admits the send under it; the flag keeps the message past 72 hours.
  run laggedUnmarkedSendTest = markS
    .then(roleSendAt("r1", 2)).then(admit(2, 1))
    .expect(rmsgOf(1).under == "S" and lim("S").charges == Set(1) and markedHolderAnswers and allInvariants)
    .then(tick).then(tick)
    .expect(not(gRsExpireRead(1)) and allInvariants)

  /// R3-H3's window (round 3) on the mechanism: a send to r1 commits its record and open key, and its decision reads
  /// the lease and mark.S before S's mark is applied, so it decides today's store. The mark is applied, and the "none
  /// waits" reads find the open key, so the answer says mail waits and the owner cannot freeze S. The store as today
  /// then follows with S still suspending.
  run h3WindowClosedTest = start
    .then(ownerSuspend("S")).then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1))
    .expect(workOf(1, 1).phase == "today" and not(rec("S").has))
    .then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(rsObserve("S")).then(noneWaits("S"))
    .expect(openKeyFound and not(st.rans.get("S").none) and not(gFreeze("S")))
    .then(rsToday(1, 1)).then(rsStoreToday(1, 1)).then(rsSettle(1, 1))
    .expect(rec("S").standing and ow.phase.get("S") == "suspending" and rmsgOf(1).under == "" and markedHolderAnswers
      and noneWaitsHolds and allInvariants)

  /// The window at row 8's decision (round 3) on the mechanism: a send commits while S's mark stands; the owner
  /// abandons and fan-out applies end (a); the decision reads mark.S ended and decides today. S's owner marks S again,
  /// and the "none waits" reads find the send's open key, so the owner cannot freeze S before the store.
  run row8PassWindowClosedTest = start
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1")).then(rsObserve("S"))
    .then(roleSend("r1")).then(ownerAbandon("S")).then(fanApplyEnd("oS", "S")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1))
    .expect(workOf(1, 1).phase == "today" and admOf(1).state == "accepting")
    .then(ownerSuspend("S")).then(fanRead("p1"))
    .then(rsObserve("S")).then(noneWaits("S"))
    .expect(not(st.rans.get("S").none) and not(gFreeze("S")))
    .then(rsToday(1, 1)).then(rsStoreToday(1, 1)).then(rsSettle(1, 1))
    .expect(rec("S").standing and rec("S").n == 2 and ow.phase.get("S") == "suspending" and rmsgOf(1).under == ""
      and markedHolderAnswers and noneWaitsHolds and allInvariants)

  /// Row 15, row 8 and M4.6: a whole-store restore to a backup taken before the store rolls the role copy back with the
  /// streams (mail of the lost hour is lost) and, in mode "charges", brings back limit.S's role charge from a later
  /// point than the rest. The admission record stays `stored`; the minute pass finds its message gone, settles it and
  /// owes the key write, which releases the charge; the record goes.
  run restoredChargeFreesTest = markS
    .then(takeBackup).then(roleSend("r1")).then(admit(1, 1))
    .then(restore("S", "charges"))
    .expect(lim("S").charges == Set(1) and admOf(1).state == "stored" and not(copyIn(1)))
    .then(fanRebuild).then(rsStart)
    .expect(not(strayChargeReleased) and lim("S").charges == Set(1))
    .then(rsPassGone(1)).then(rsOwed(1))
    .expect(lim("S").charges == Set() and admOf(1).state == "gone" and admOf(1).owes == "")
    .then(ownerRewrite("S")).then(fanRead("p1")).then(ownerAbandon("S")).then(fanApplyEnd("oS", "S"))
    .then(fanDropLimit("S")).then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S")).then(removeS)
    .expect(restoredRecordFreed and not(rec("S").has) and allInvariants)

  /// Row 15: a role message stored before the backup comes back with the restore, under its charge on the restored
  /// limit.S; it is received, the owed key write releases the charge, and the record goes.
  run restoredCopyReceivedTest = markS
    .then(roleSend("r1")).then(admit(1, 1)).then(takeBackup).then(restore("S", "whole"))
    .expect(copyIn(1) and lim("S").charges == Set(1) and rec("S").standing)
    .then(fanRebuild).then(rsStart)
    .then(ownerRewrite("S")).then(fanRead("p1")).then(ownerAbandon("S")).then(fanApplyEnd("oS", "S"))
    .then(presenceBack("S")).then(rsReceive(1)).then(rsOwed(1))
    .then(fanDropLimit("S")).then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S")).then(removeS)
    .expect(not(rec("S").has) and not(lim("S").has) and allInvariants)

  /// Row 2 (F6) and M2.2: T claims a role during its suspend, after the role service answered; the claim withdraws the
  /// answer, so the owner cannot freeze until a fresh answer, which says that a message waits.
  run claimDuringSuspendTest = start
    .then(ownerSuspend("T")).then(fanRead("p2")).then(fanCountWrite("p2")).then(fanCreate("p2"))
    .then(rsObserve("T")).then(noneWaits("T"))
    .then(roleSend("r2")).then(asToday(1, 1)).then(hardClaim("r2", "T"))
    .expect(not(st.rans.get("T").has) and not(gFreeze("T")))
    .then(noneWaits("T"))
    .expect(st.rans.get("T").has and not(st.rans.get("T").none) and not(gFreeze("T")) and allInvariants)

  /// Row 2 (F6) and M2.2: a "none waits" answer whose reads came before the claim arrives after it; its order is
  /// older than the claim, so the owner does not freeze on it.
  run lateNoneAnswerTest = start
    .then(ownerSuspend("T")).then(fanRead("p2")).then(fanCountWrite("p2")).then(fanCreate("p2"))
    .then(rsObserve("T")).then(rsNwStart("T")).then(rsNwLeases("T")).then(rsNwMark2("T")).then(rsNwFlags("T"))
    .then(rsNwOpen("T")).then(rsNwStored("T"))
    .then(roleSend("r2")).then(asToday(1, 1)).then(hardClaim("r2", "T")).then(rsNwAnswer("T"))
    .expect(lateAnswerArrived and st.rans.get("T").none and not(gFreeze("T")) and allInvariants)
    .then(noneWaits("T"))
    .expect(not(st.rans.get("T").none) and not(gFreeze("T")) and allInvariants)

  /// Row 7: copies wait when the frozen agent's presence lapses; fan-out stores a wake and the owner resumes.
  run wakeResumeTest = start
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(rsObserve("S")).then(noneWaits("S"))
    .then(sendMsg("S")).then(fanRead("p1")).then(ownerWoken("S"))
    .expect(act.name == "ownerIgnoresWake")
    .then(ownerFreeze("S")).then(fanWakeAgain("S")).then(ownerWoken("S"))
    .expect(wokenForMail and ow.phase.get("S") == "run" and allInvariants)

  /// Row 7 and M3.4: the store under the charge stores the wake for the frozen holder; the owner resumes and the
  /// session receives the message.
  run roleMailWakeTest = storeMarkedRoleMail
    .then(ownerWoken("S"))
    .expect(wokenForRoleMail and ow.phase.get("S") == "run")
    .then(rsReceive(1)).then(rsOwed(1))
    .expect(lim("S").charges == Set() and allInvariants)

  /// Row 15 and M4.6: after a restore the role service reads every mark again before it acts; the rewritten mark is
  /// another mark (N=2), so the old flags become anchors; it sees the end, puts taken.S, and the record goes.
  run restoreRereadTest = markS
    .then(takeBackup).then(restore("T", "whole"))
    .expect(not(gObserve("S")) and not(gRsTaken("S")))
    .then(fanRebuild).then(ownerRewrite("S")).then(fanRead("p1")).then(rsStart)
    .expect(not(lease("r1").flag.has) and lease("r1").anchor.get("pa") >= 0)
    .then(ownerAbandon("S")).then(fanApplyEnd("oS", "S")).then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S"))
    .then(removeS)
    .expect(not(rec("S").has) and allInvariants)

  /// Fix R2-G4: T comes back after (b) before the role service applied that end, claims r1 and is marked again; the
  /// old end, which the newer mark replaced, releases nothing, so T keeps r1 under its standing mark.
  run staleEndAfterReturnTest = start
    .then(ownerSuspend("T")).then(fanRead("p2")).then(fanCountWrite("p2")).then(fanCreate("p2")).then(rsObserve("T"))
    .then(ownerDelete("T")).then(fanApplyEnd("oT", "T")).then(rsObserve("T"))
    .then(sessionReturns("T")).then(hardClaim("r1", "T")).then(ownerSuspend("T")).then(fanRead("p2"))
    .expect(rec("T").standing and rec("T").n == 2 and not(gRsApply("T")))
    .then(rsObserve("T"))
    .expect(st.holder.get("r1") == "T" and olderEndNeverApplied and allInvariants)

  /// Row 6: T comes back after (c) and its owner marks it again with a higher N; the mark takes the ended record again.
  run sessionReturnsTest = start
    .then(ownerSuspend("T")).then(fanRead("p2")).then(fanCountWrite("p2")).then(fanCreate("p2"))
    .then(sessionEnd("T")).then(fanEndC("T")).then(ownerAbandon("T"))
    .then(sessionReturns("T")).then(ownerSuspend("T")).then(fanRead("p2"))
    .expect(returnedSessionMarked and rec("T").standing and rec("T").n == 2 and st.count == 1 and allInvariants)

  /// Row 3 with F7's fix dropped: T's mark N=2, published before its session ended, reaches fan-out after the end;
  /// it takes the ended record again, and fan-out writes (c) into it again.
  run markAfterSessionEndTest = start
    .then(ownerSuspend("T")).then(fanRead("p2")).then(fanCountWrite("p2")).then(fanCreate("p2"))
    .then(ownerAbandon("T")).then(fanApplyEnd("oT", "T")).then(ownerSuspend("T")).then(sessionEnd("T"))
    .then(fanRead("p2")).then(fanEndC("T"))
    .expect(not(rec("T").standing) and rec("T").n == 2 and rec("T").endKind == "c" and allInvariants)

  /// Row 15 and F5: a restore leaves limit.S one too high; the owner's rewritten mark takes the restored record with
  /// no second slot, and once the mailbox holds no counted record fan-out zeroes the copy count.
  run restoredLimitFreesTest = markS
    .then(sendMsg("S")).then(fanRead("p1")).then(takeBackup).then(restore("S", "copies"))
    .expect(lim("S").units == 2)
    .then(fanRebuild).then(rsStart).then(ownerRewrite("S")).then(fanRead("p1"))
    .expect(restoredMarkRetaken and rec("S").standing and rec("S").n == 2 and st.count == 1 and oneSlotPerSession)
    .then(ownerAbandon("S")).then(fanApplyEnd("oS", "S")).then(presenceBack("S")).then(handle("S"))
    .then(fanFloor("S")).then(fanDelHandled("S"))
    .expect(lim("S").units == 1)
    .then(fanZeroCopies("S")).then(fanDropLimit("S"))
    .then(rsObserve("S")).then(rsApply("S")).then(rsTaken("S")).then(removeS)
    .expect(restoredRecordFreed and not(rec("S").has) and allInvariants)

  // ===== The mechanism's own paths =====

  /// M3.3 and M3.5: two attempts on one record. Replica 1 reads limit.S absent and names the record; replica 2's pass
  /// resumes it, charges, stores and settles; T claims r1 and receives the message; the receipt settles the record and
  /// the owed key write removes the charge, leaving an explicit zero that fan-out may not delete while the mark stands.
  /// Replica 1's stale batch, which expects limit.S absent, fails, and no second charge lands.
  run twoAttemptsChargeOnceTest = markS
    .then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1)).then(rsLimitRead(1, 1)).then(rsName(1, 1))
    .then(rsPass(2, 1)).then(rsRecRead(2, 1)).then(rsResume(2, 1)).then(rsLimitRead(2, 1)).then(rsName(2, 1))
    .then(rsChargeBatch(2, 1)).then(rsStoreCopy(2, 1)).then(rsSettle(2, 1))
    .then(hardClaim("r1", "T")).then(rsReceive(1)).then(rsOwed(1))
    .expect(twoAttemptsAtOnce and lim("S").has and lim("S").charges == Set() and not(gDropLimit("S")))
    .then(rsChargeBatch(1, 1))
    .expect(workOf(1, 1).phase == "rec" and lim("S").charges == Set() and chargeOnce and chargeHasRecord and allInvariants)
    .then(rsRecRead(1, 1))
    .expect(not(hasWork(1, 1)) and allInvariants)

  /// M3.3: a named record that never stored ends at 73 hours while limit.S is absent and mark.S still stands at the
  /// record's m; its owed key write creates an explicit zero under the mark check.
  run explicitZeroAt73Test = markS
    .then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1)).then(rsLimitRead(1, 1)).then(rsName(1, 1))
    .then(tick).then(tick).then(rsEndAccepting(1)).then(rsOwed(1))
    .expect(zeroKeyCreated and lim("S").has and lim("S").units == 0 and lim("S").charges == Set() and allInvariants)

  /// M4.4: S's soft claim by T is refused while the flag on r1's lease stands, whatever S's presence.
  run softClaimRefusedByFlagTest = markS
    .then(softClaim("r1", "T"))
    .expect(claimRefusedByFlag and st.holder.get("r1") == "S" and markedHolderKeepsRoles and allInvariants)

  /// M4.3 and M4.1: a message stored as today before S's mark; once due, the expiry pass finds S's mark standing with
  /// no flag, writes the flag, and expires nothing.
  run expiryWritesFlagTest = start
    .then(roleSend("r1")).then(asToday(1, 1))
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(tick).then(tick).then(rsExpireRead(1))
    .expect(expiryBlockedByMark and lease("r1").flag.has and st.rmsgs.exists(m => m.id == 1) and allInvariants)

  /// M4.2 and row 10: end (a) at t=1 turns S's flag into the anchor at the end's time, so the message stored at t=0
  /// keeps until 72 hours after the end, not 72 hours after its store.
  run endAnchorKeepsTest = storeMarkedRoleMail
    .then(tick).then(ownerResume("S")).then(fanApplyEnd("oS", "S")).then(rsObserve("S")).then(rsApply("S"))
    .expect(lease("r1").anchor.get("pa") == 1 and not(lease("r1").flag.has))
    .then(tick)
    .expect(not(gRsExpireRead(1)))
    .then(tick).then(rsExpireRead(1)).then(rsExpireCommit(1))
    .expect(not(st.rmsgs.exists(m => m.id == 1)) and flaggedMailKept and roleExpiryAfterAppliedEnd and allInvariants)

  /// M4's narrowing of row 10, observed: a message stored as today before S's mark, a hard claim by T while the mark
  /// stands but before any path wrote the flag, so the claim's write leaves no anchor; the message expires 72 hours
  /// after its store, one tick (36 hours) after the change of holder. R18's line "keeps until 72 hours after the mark
  /// ends or the role changes holder" would keep it to t=3. Claims no property of the mechanism (no flag stood).
  run claimBeforeFlagObservation = start
    .then(roleSend("r1")).then(asToday(1, 1))
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(tick).then(hardClaim("r1", "T"))
    .expect(rec("S").standing and lease("r1").anchor.get("pa") == -1)
    .then(tick).then(rsExpireRead(1)).then(rsExpireCommit(1))
    .expect(now == 2 and not(st.rmsgs.exists(m => m.id == 1)) and flaggedMailKept and allInvariants)

  // ===== Mechanism v10's scenarios and the parts' own paths =====

  /// v10's scenario 1, two marks of one session with different project sets, and v10's last change (replaceFlag): mark
  /// N=1 names pa and pb; a send of project pb is admitted under it. The owner resumes and fan-out applies the end, but
  /// the role service has not applied it when the owner marks S again with N=2, naming only pa. The "none waits" flag
  /// write for N=2 finds N=1's flag and first turns it into an anchor at its own time for pa and pb, so the pb message,
  /// which N=2 does not protect, keeps until 72 hours after that anchor.
  run twoMarksDifferentProjectsTest = start
    .then(ownerSuspendWith("S", Set("pa", "pb"))).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(rsObserve("S")).then(noneWaits("S")).then(ownerFreeze("S"))
    .then(roleSendOf("r1", "pb", 1)).then(admit(1, 1))
    .expect(rmsgOf(1).under == "S" and rmsgOf(1).proj == "pb" and lease("r1").flag.projects == Set("pa", "pb"))
    .then(tick).then(ownerResume("S")).then(fanApplyEnd("oS", "S"))
    .then(ownerSuspendWith("S", Set("pa"))).then(fanRead("p1")).then(rsObserve("S")).then(noneWaits("S"))
    .expect(flagOfAnotherMarkReplaced and lease("r1").flag.n == 2 and lease("r1").flag.projects == Set("pa")
      and lease("r1").anchor.get("pb") == 1 and lease("r1").anchor.get("pa") == 1 and st.rans.get("S").none and allInvariants)
    .then(tick)
    .expect(not(gRsExpireRead(1)))
    .then(tick).then(rsExpireRead(1)).then(rsExpireCommit(1))
    .expect(not(st.rmsgs.exists(m => m.id == 1)) and flaggedMailKept and allInvariants)

  /// v10's scenario 2, a same-N retry that rewrites mark.<sid> (the open point, modelled as fan-out's fanReadRewriting):
  /// an attempt names the record (S, m); the owner's retry rewrites mark.S at a new sequence with the same N. The flag
  /// names the mark, not the sequence, so it stays. The attempt's batch, which expects m, fails; the resume finds the
  /// sequence moved and no charge, clears the name, decides afresh on the flag that still stands, names (S, m') and
  /// charges once.
  run sameNRetryRewritesMarkTest = markS
    .then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1)).then(rsLimitRead(1, 1)).then(rsName(1, 1))
    .then(ownerRepublish("S")).then(fanReadRewriting("p1"))
    .expect(sameNRewriteApplied and rec("S").standing and lease("r1").flag.has and not(staleFlag("r1")) and admOf(1).nm != st.markSeq.get("S"))
    .then(rsChargeBatch(1, 1))
    .expect(chargeBatchRefused and workOf(1, 1).phase == "rec")
    .then(rsRecRead(1, 1)).then(rsResume(1, 1)).then(rsResumeLimit(1, 1)).then(rsClear(1, 1))
    .then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1)).then(rsLimitRead(1, 1)).then(rsName(1, 1)).then(rsChargeBatch(1, 1))
    .then(rsStoreCopy(1, 1)).then(rsSettle(1, 1))
    .expect(rmsgOf(1).under == "S" and admOf(1).nm == st.markSeq.get("S") and lim("S").charges == Set(1) and chargeOnce
      and lease("r1").flag.has and allInvariants)

  /// Row 2's owner side (v84; INFRA-9380 agreed it in v88), observed: a message to r1 is stored as today before S's
  /// mark. Fan-out applies the mark and answers "applied", clean. On v84's rule the owner cannot freeze yet; an owner
  /// that froze on fan-out's answer alone leaves that message waiting, uncounted, for a frozen agent.
  run freezeOnFanoutAnswerObservation = start
    .then(roleSend("r1")).then(asToday(1, 1))
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .expect(gFanoutAnswered("S") and not(gFreeze("S")))
    .then(ownerFreezeOnFanoutAnswer("S"))
    .expect(ow.phase.get("S") == "suspended" and not(freezeLeavesNoUncountedRoleMail))
  /// The same schedule on v84's rule: the role service's answer finds the stored message and says mail waits.
  run freezeOnRoleServiceAnswerTest = start
    .then(roleSend("r1")).then(asToday(1, 1))
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(rsObserve("S")).then(noneWaits("S"))
    .expect(not(st.rans.get("S").none) and not(gFreeze("S")) and freezeLeavesNoUncountedRoleMail and allInvariants)

  /// Part 1 (M1.2, M1.3): two attempts on one record race. Replica 1 reads no mark and decides today; replica 2's pass
  /// reads the record undecided, then the lease and the mark, which has just been applied. Replica 1's decision lands
  /// first, so replica 2's name fails; replica 2 reads the record again, follows `today` and stores the copy, and
  /// replica 1 finds it. One decision, one copy, no charge.
  run decideOnceRaceTest = start
    .then(ownerSuspend("S")).then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1))
    .then(rsPass(2, 1)).then(rsRecRead(2, 1)).then(rsLeaseRead(2, 1))
    .then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(rsMarkRead(2, 1)).then(rsDecFlag(2, 1)).then(rsLimitRead(2, 1))
    .then(rsToday(1, 1)).then(rsName(2, 1))
    .expect(workOf(2, 1).phase == "rec" and admOf(1).dec == "today")
    .then(rsRecRead(2, 1)).then(rsStoreToday(2, 1)).then(rsStoreToday(1, 1)).then(rsSettle(2, 1)).then(rsSettle(1, 1)).then(rsRecRead(1, 1))
    .expect(decidedOnce and rmsgOf(1).under == "" and not(lim("S").has) and admOf(1).state == "stored" and rs.work == Set()
      and allInvariants)

  /// Part 1 (M1.5): the decision `today` is written before the mark is applied; the open key stays until the settle,
  /// so the "none waits" reads find it and the owner cannot freeze before the store.
  run todayDecisionBeforeMarkTest = start
    .then(ownerSuspend("S")).then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1)).then(rsToday(1, 1))
    .then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1")).then(rsObserve("S")).then(noneWaits("S"))
    .expect(openKeyFound and not(st.rans.get("S").none) and not(gFreeze("S")))
    .then(rsStoreToday(1, 1)).then(rsSettle(1, 1))
    .expect(markedHolderAnswers and noneWaitsHolds and allInvariants)

  /// Part 2 (M2.3's order): the open-key read finds the send still open; the send then stores its copy and settles;
  /// the stored-message read that follows finds the copy. The answer says mail waits.
  run openThenStoredOrderTest = start
    .then(ownerSuspend("S")).then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1)).then(rsToday(1, 1))
    .then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1")).then(rsObserve("S"))
    .then(rsNwStart("S")).then(rsNwLeases("S")).then(rsNwMark2("S")).then(rsNwFlags("S")).then(rsNwOpen("S"))
    .then(rsStoreToday(1, 1)).then(rsSettle(1, 1)).then(rsNwStored("S")).then(rsNwAnswer("S"))
    .expect(not(st.rans.get("S").none) and not(gFreeze("S")) and freezeLeavesNoUncountedRoleMail and allInvariants)

  /// Part 4 (M4.1, M4.5, M4.2): a send's decision finds S's mark standing with no flag on r1's lease, writes the flag,
  /// then admits; T's hard claim at t=1 turns the flag into an anchor at its own time, so the message keeps until t=3.
  run admitWritesFlagTest = start
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(roleSend("r1")).then(rsLeaseRead(1, 1)).then(rsMarkRead(1, 1))
    .expect(workOf(1, 1).phase == "flag")
    .then(rsDecFlag(1, 1)).then(rsLimitRead(1, 1)).then(rsName(1, 1)).then(rsChargeBatch(1, 1)).then(rsStoreCopy(1, 1)).then(rsSettle(1, 1))
    .expect(lease("r1").flag.has and rmsgOf(1).under == "S" and noActWithoutFlag)
    .then(tick).then(hardClaim("r1", "T"))
    .expect(lease("r1").anchor.get("pa") == 1 and not(lease("r1").flag.has))
    .then(tick)
    .expect(not(gRsExpireRead(1)))
    .then(tick).then(rsExpireRead(1)).then(rsExpireCommit(1))
    .expect(roleExpiryAfterAppliedEnd and flaggedMailKept and allInvariants)

  /// Part 4 (M4.4): the presence path finds S lapsed with its mark standing and no flag on r2's lease; it writes the flag
  /// and refuses, and S keeps r2.
  run presenceWritesFlagTest = start
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1")).then(presenceLapse("S"))
    .then(presenceCheck("r2"))
    .expect(claimRefusedByFlag and lease("r2").flag.has and st.holder.get("r2") == "S" and allInvariants)

  /// Row 3's case (2), as INFRA-7055 asks for round 4: S's mark under its first binding (generation 0) stands with its
  /// flags; S's owner deletes the actor and puts (b), which fan-out has not applied; S returns as a new actor under
  /// generation 1 and is marked again, and that mark takes the record, so the first binding's end never applies. The
  /// new mark's "none waits" finds the old binding's flag on S's leases and replaces it, first turning it into an anchor
  /// (M4.1); the message admitted under the old mark is counted, so mail waits.
  run newBindingReplacesFlagTest = start
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(rsObserve("S")).then(noneWaits("S")).then(ownerFreeze("S"))
    .then(roleSend("r1")).then(admit(1, 1))
    .then(ownerDelete("S")).then(sessionReturns("S")).then(ownerSuspend("S")).then(fanRead("p1"))
    .expect(rec("S").standing and rec("S").gen == 1 and rec("S").n == 2 and not(gApplyEnd("oS", "S"))
      and lease("r1").flag.gen == 0 and lease("r1").flag.n == 1)
    .then(rsObserve("S")).then(noneWaits("S"))
    .expect(flagOfAnotherMarkReplaced and lease("r1").flag.gen == 1 and lease("r1").flag.n == 2
      and lease("r1").anchor.get("pa") == 0 and lease("r2").anchor.get("pb") == 0
      and not(st.rans.get("S").none) and allInvariants)
    .then(tick).then(tick)
    .expect(not(gRsExpireRead(1)) and allInvariants)

  /// Round 3's model defect at restore (evidence-r3/model-defects/, recordKeepsItsMail): the backup holds no record of
  /// S; S is marked and a role message is charged to limit.S; a restore in mode "charges" must not bring limit.S back
  /// for a session whose record the backup does not hold.
  run restoreChargesNoRecordTest = start
    .then(takeBackup)
    .then(ownerSuspend("S")).then(fanRead("p1")).then(fanCountWrite("p1")).then(fanCreate("p1"))
    .then(rsObserve("S")).then(noneWaits("S")).then(ownerFreeze("S"))
    .then(roleSend("r1")).then(admit(1, 1))
    .expect(lim("S").charges == Set(1))
    .then(restore("S", "charges"))
    .expect(not(rec("S").has) and not(lim("S").has) and recordKeepsItsMail and allInvariants)

  /// Round 3's 65-step trace on which H1-B's cap-1 seed-1 run stopped at goneSessionFrees
  /// (evidence-r3/model-defects/), step for step, each role-service step replaced by the mechanism's steps for it: the
  /// "none waits" read for T starts where round 3's answer read was and finishes where its answer was sent. Each send
  /// is decided and stored as today right after its record commits, not some ticks later as in round 3, since no pass
  /// stores a copy 72 hours after the record's creation (row 8). The restore brings message 1's copy back with the
  /// streams, so it is received again.
  /// After R3-H2's restore case T came back, running and present, with a kept copy it has not yet handled, so the
  /// record waits for T to handle that copy and goneSessionFrees holds with its exemption.
  action goneDefectFirstHalf = initWith(List("oT"))
    .then(foreignMarkWith("T", 1)).then(fanRead("p2")).then(sendMsg("S")).then(tick).then(ownerDelete("S")).then(tick)
    .then(fanRead("p1")).then(contextCreatedWith("S", "oT")).then(ownerSuspend("T")).then(fanRead("p2")).then(tick)
    .then(fanCountWrite("p2")).then(sendMsg("T")).then(fanCreate("p2")).then(fanRead("p2")).then(roleSend("r1")).then(asToday(1, 1))
    .then(rsObserve("T")).then(rsNwStart("T")).then(roleSend("r2")).then(asToday(1, 2)).then(tick).then(tick).then(sendMsg("T")).then(tick)
    .then(fanRead("p2")).then(tick).then(tick).then(sendMsg("T"))
    .then(rsNwLeases("T")).then(rsNwMark2("T")).then(rsNwFlags("T")).then(rsNwOpen("T")).then(rsNwStored("T"))
    .then(rsNwAnswer("T")).then(handle("T"))
  action goneDefectSecondHalf = goneDefectFirstHalf
    .then(ownerDelete("T")).then(fanApplyEnd("oT", "T")).then(sendMsg("T")).then(fanRead("p2")).then(ownerWoken("T"))
    .then(sessionReturns("T")).then(rsObserve("T")).then(sendMsg("S"))
    .then(rsApply("T")).then(ownerDelete("T")).then(takeBackup).then(sessionReturns("S")).then(rsReceive(1))
  run goneSessionDefectTraceTest = goneDefectSecondHalf
    .then(restore("T", "copies")).then(sessionReturns("T")).then(fanRebuild).then(handle("S")).then(rsStart).then(fanBC("T"))
    .then(ownerDelete("T")).then(fanFloor("T")).then(fanRead("p1")).then(handle("S")).then(fanReplayEnd("oT", "T"))
    .then(fanRead("p2")).then(rsApply("T")).then(ownerRewrite("T")).then(rsReceive(1)).then(ownerRewrite("S"))
    .then(rsReceive(2)).then(fanDelHandled("T")).then(ownerDelete("S")).then(sessionReturns("S")).then(sessionReturns("T"))
    .expect(rec("T").has and awake("T") and copiesWait("T") and goneSessionFrees)
}
