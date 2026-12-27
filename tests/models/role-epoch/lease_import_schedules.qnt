// The schedules of the import, by name: what a scan takes and leaves out, the commit mark with the
// guard and the recovery's fence, and the recovery of a role whose lease, records or newest old mail
// were lost. An open counterexample asserts the property that it breaks.
module lease_import_schedules {
  import role_epoch as R from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_import_state.* from "./lease_import_state"
  import lease_import.* from "./lease_import"

  action startImport(s: ImportState): bool = all { R::init, apply(importNow(s)) }

  // The model refuses the step of request after schedule. A run that ends in a step that fails
  // leaves no state for it, so the state before it holds the request, for the code to refuse too.
  run refusesImport(schedule: bool, name: str, id: int, step: bool): bool =
    schedule
      .then(commit({ ...now, outcome: { ...NO_OUTCOME, name: name, pub: id, refused: true } }))
      .then(step.fail())

  pure def framesOf(frames: List[Frame]): ImportState =
    { ...NO_IMPORTS, frames: frames.indices().map(i => i + 1).mapBy(o => frames[o - 1]), tail: frames.length() }
  pure val ONE_KEPT: ImportState = framesOf([keptFrame(1, 0)])
  pure val TWO_KEPT: ImportState = framesOf([keptFrame(1, 0), keptFrame(2, 0)])
  // Mail that no import made, beside one kept message, while the role is served.
  pure val CANONICAL_MAIL: ImportState = {
    ...ONE_KEPT,
    copies: Map(9 -> { message: 9, anchor: 0, stored: 0, at: 0, history: 1, seq: 1, after: 0 }),
    mail: 1,
    granted: true,
    bucket: { ...NO_IMPORT_STORE, lease: "active", records: Map(9 -> { message: 9, anchor: 0, staged: 0, debt: false, decision: "", owed: false }) },
  }

  pure def dataTo(s: ImportState, m: int, path: str): int = s.events.select(e => e.kind == "data" and e.message == m and e.path == path).length()
  pure def noticesTo(s: ImportState, m: int): int = s.events.select(e => e.kind == "notice" and e.message == m).length()
  pure def allHold(s: ImportState): bool = allAccounted(s) and endIsFinal(s) and onePublication(s) and leaseHadProof(s)

  run takesATurn(before: bool): bool = before.then(importOldRead).then(importOldTurn)
  run scans(before: bool): bool = before.then(importFence).then(importReadLog(true)).then(importReadLanes(true))
  run moveScans(before: bool): bool = scans(before.then(importPrepare))
  run recoveryScans(before: bool): bool = scans(before.then(importGuard))
  run imports1(before: bool): bool = before.then(importStoreCopy(1)).then(importStage(1))
  run aborts(before: bool): bool = before.then(importLapse).then(importAbort)
  run keepsNoLease(before: bool): bool = before.then(importUnguard).then(importResume)
  run commits(before: bool): bool = before.then(importCommit).then(importMark)

  run committedMove = imports1(moveScans(startImport(ONE_KEPT))).then(importCommit)
  run finishedMove = committedMove.then(importMark).then(importRetire(1)).then(importComplete(1)).then(importFinish)
  run finishedMoveOfTwo = commits(imports1(moveScans(startImport(TWO_KEPT))).then(importStoreCopy(2)).then(importStage(2)))
    .then(importRetire(1)).then(importRetire(2)).then(importComplete(1)).then(importComplete(2)).then(importFinish)
  run abortedMove = aborts(imports1(moveScans(startImport(ONE_KEPT))))

  // A first move imports every original, and the holder gets each message once.
  run importMovesTheRoleTest = finishedMoveOfTwo
    .then(importDeliver(1))
    .then(importDecide(1, "handled"))
    .then(importDeliver(2))
    .expect(dataTo(imports, 1, "canonical") == 1 and dataTo(imports, 2, "canonical") == 1 and allHold(imports))

  // A verified control frame and the forward that it withdraws are left out. The other occurrence of
  // the message is imported under the deadline of the earliest one.
  run importLeavesOutAWithdrawnForwardTest =
    imports1(moveScans(startImport(framesOf([forwardFrame(1, 2, 0), withdrawalFrame(1, 1, true), forwardFrame(1, 1, 0)]))))
      .expect(imports.job.eligible == Set(3) and imports.copies.get(1).anchor == 1 and imports.bucket.groups.get(1).of == Set(1, 3))

  // A lookalike of a control frame erases no original.
  run importLookalikeErasesNothingTest = moveScans(startImport(framesOf([forwardFrame(1, 1, 0), withdrawalFrame(1, 1, false)])))
    .expect(imports.job.eligible == Set(1))

  // A kept copy past its keep window with its exact end notice stored is not delivered and causes no
  // further notice.
  run keptEnds(before: bool): bool = takesATurn(before.then(importAge(1))).then(importOldEnd(1)).then(importOldRelease)
  run importLeavesOutAnEndedCopyTest = commits(moveScans(keptEnds(startImport(ONE_KEPT))))
    .then(importFinish)
    .expect(imports.copies == Map() and noticesTo(imports, 1) == 1 and dataTo(imports, 1, "canonical") == 0 and allHold(imports))

  // The same copy without the notice stays an original, whatever its age.
  run importTakesALateCopyWithoutNoticeTest = commits(imports1(moveScans(startImport(ONE_KEPT).then(importAge(1)))))
    .then(importRetire(1)).then(importComplete(1)).then(importFinish)
    .then(importDeliver(1))
    .expect(dataTo(imports, 1, "canonical") == 1 and allHold(imports))

  // The old path ends the first attempt, and the later one still stands: the live attempt is imported,
  // and the first still sets the 72 hours.
  run endedThenForwarded = keptEnds(takesATurn(startImport(ONE_KEPT)).then(importOldForward(1)).then(importOldRelease))
  run liveAttemptImported = commits(imports1(moveScans(endedThenForwarded)))
    .then(importRetire(3)).then(importComplete(1)).then(importFinish)
  run importTakesTheLiveAttemptTest = liveAttemptImported
    .expect(imports.copies.get(1).anchor == 1 and imports.carries.get(1) == Set(3))
    .then(importAge(3))
    .then(importAge(1))
    .then(importDecide(1, "expired"))
    .then(importTell(1))
    .expect(noticesTo(imports, 1) == 2 and dataTo(imports, 1, "canonical") == 0 and allHold(imports))

  // A read of F(R), of the lanes or of the end notices that is not complete proves nothing.
  run importRefusesAnIncompleteScanTest = refusesImport(
    startImport(ONE_KEPT).then(importPrepare).then(importFence).then(importReadLog(true)).then(importReadLanes(false)), "importCommit", 0, importCommit)
  run recoveryRefusesAnIncompleteLogTest = refusesImport(
    abortedMove.then(importLoseBucket).then(importGuard).then(importFence).then(importReadLog(false)), "importReadLanes", 0, importReadLanes(true))
  run recoveryRefusesAnIncompleteScanTest = refusesImport(
    abortedMove.then(importLoseBucket).then(importGuard).then(importFence).then(importReadLog(true)).then(importReadLanes(false)), "importUnguard", 0, importUnguard)

  // No original is retired before the mark, also after a crash between the commit and the mark. The
  // continuation tries the same mark, and one after the mark retires.
  run importRetiresOnlyAfterTheMarkTest = refusesImport(committedMove.then(importCrash(false)), "importRetire", 1, importRetire(1))
  run importSeeksItsMarkAfterACrashTest = committedMove
    .then(importCrash(false))
    .then(importSeekMark)
    .then(importMark)
    .then(importRetire(1)).then(importComplete(1)).then(importFinish)
    .then(importDeliver(1))
    .expect(dataTo(imports, 1, "canonical") == 1 and allHold(imports))
  run importRetiresAfterACrashBehindTheMarkTest = committedMove
    .then(importMark)
    .then(importCrash(false))
    .then(importRetire(1)).then(importComplete(1)).then(importFinish)
    .then(importDeliver(1))
    .expect(dataTo(imports, 1, "canonical") == 1 and allHold(imports))

  // A mark that waits at a full store lands after the move's deadline, and nothing is delivered
  // before it.
  run waitingMark = committedMove.then(importFill(true)).then(importLapse)
  run importMarkWaitsAtAFullStoreTest = refusesImport(waitingMark, "importMark", 1, importMark)
  run importMarkLandsAfterTheDeadlineTest = waitingMark
    .then(importFill(false))
    .then(importMark)
    .expect(outcome.result == "stored")
    .then(importRetire(1)).then(importComplete(1)).then(importFinish)
    .expect(allHold(imports))

  // A mark that is the last message of F(R) refuses an old-path turn and a move's fence, also with the
  // lease lost, and a release of an earlier turn does not follow it.
  run oldTurnStopsAtTheMarkTest = finishedMove.then(importLoseBucket).then(importOldRead).expect(outcome.result == "refused")
  run moveFenceStopsAtTheMarkTest = startImport({ ...ONE_KEPT, log: [fenceAt(1, 2), commitAt(1, 3)], tail: 3, next: 2 })
    .then(importPrepare)
    .then(importFence)
    .expect(outcome.result == "refused" and imports.job.fence == 0)
  run lateReleaseStopsAtTheMarkTest = commits(moveScans(takesATurn(startImport(framesOf([])))))
    .then(importOldRelease)
    .expect(outcome.result == "refused")

  // The lease is lost while the mark is pending, and an old-path turn or the recovery's fence comes
  // after the move's: the attempt writes nothing, also where that recovery keeps no lease.
  run pendingMarkStopsAtATurnTest = takesATurn(committedMove.then(importLoseBucket)).then(importMark).expect(outcome.result == "refused")
  run pendingMarkStopsAtTheRecoveryFenceTest = keepsNoLease(recoveryScans(committedMove.then(importLoseBucket)))
    .then(importMark)
    .expect(outcome.result == "refused" and imports.bucket.lease == "absent" and allHold(imports))
  // A role that nothing but F(R) names is fenced too, before the attempt of its empty first move lands.
  run recoveryFencesAnEmptyRoleTest = keepsNoLease(recoveryScans(moveScans(startImport(framesOf([]))).then(importCommit).then(importLoseBucket)))
    .then(importMark)
    .expect(outcome.result == "refused" and imports.bucket.lease == "absent")

  // The guard refuses a writer that reads F(R) after the recovery's fence, and the fence the write of
  // one that took its turn before the guard.
  run guardRefusesALateTurnTest = recoveryScans(abortedMove.then(importLoseBucket)).then(importOldRead).expect(outcome.result == "refused")
  run fenceRefusesAnEarlierTurnsWriteTest = recoveryScans(takesATurn(abortedMove.then(importLoseBucket)))
    .then(importOldKeep)
    .expect(outcome.result == "refused" and imports.frames.keys() == Set(1))

  // A recovery that crashes at each step keeps its guard and finds its fence again.
  run guardOutlivesACrashTest = scans(scans(abortedMove.then(importLoseBucket).then(importGuard)).then(importCrash(false)))
    .expect(imports.bucket.lease == "guard" and imports.log.length() == 2)
    .then(importUnguard)
    .then(importResume)
    .expect(imports.bucket.lease == "absent" and allHold(imports))

  // A committed move retired its originals, and its lease and records are lost: the mark proves the
  // lease, and each message comes once from one path.
  run rebuilt(before: bool): bool = recoveryScans(before.then(importLoseBucket))
  run recoveryRebuildsTheLeaseTest = commits(rebuilt(finishedMoveOfTwo).then(importStage(1)).then(importStage(2)))
    .then(importRetire(1)).then(importRetire(2)).then(importComplete(1)).then(importComplete(2)).then(importFinish)
    .then(importAdopt(1)).then(importAdopt(2)).then(importServe)
    .then(importDeliver(1))
    .then(importDeliver(2))
    .expect(dataTo(imports, 1, "canonical") == 1 and dataTo(imports, 2, "canonical") == 1 and imports.mail == 2 and allHold(imports))

  // The same with no copy left: the lease comes back on the mark alone, and a message whose copy and
  // record are both lost is imported again.
  run handledAndSwept = finishedMove.then(importDeliver(1)).then(importDecide(1, "handled")).then(importSweep(1))
  run recoveryImportsAgainWhatBothStoresLostTest = commits(imports1(rebuilt(handledAndSwept)))
    .expect(imports.bucket.lease == "active" and imports.mail == 2 and allHold(imports))
  // That holds after a refusal too: nothing associates its notice any more.
  run recoveryRepeatsARefusedMessageOnlyWhenBothAreLostTest =
    commits(imports1(rebuilt(finishedMove.then(importDecide(1, "refused")).then(importTell(1)).then(importSweep(1)))))
      .then(importRetire(1)).then(importComplete(1)).then(importFinish).then(importAdopt(1)).then(importServe)
      .then(importDeliver(1))
      .expect(dataTo(imports, 1, "canonical") == 1 and allHold(imports))
  // With the copy left, its stored notice names the decision, and nothing is delivered.
  run recoveryKeepsAToldRefusalTest =
    commits(rebuilt(finishedMove.then(importDecide(1, "refused")).then(importTell(1))).then(importStage(1)))
      .then(importRetire(1)).then(importComplete(1)).then(importFinish).then(importAdopt(1)).then(importServe)
      .expect(imports.bucket.records.get(1).decision == "refused" and undecidedMail(imports) == Set() and allHold(imports))

  // The mark is lost too, and mail that no import made proves the lease. The old path accepted a new
  // message after the loss, which the recovery imports.
  run mailAfterTheLoss(before: bool): bool = takesATurn(before.then(importLoseBucket)).then(importOldKeep).then(importOldRelease)
  run recoveryImportsMailAfterTheLossTest = commits(imports1(recoveryScans(mailAfterTheLoss(startImport(CANONICAL_MAIL)))).then(importStoreCopy(2)).then(importStage(2)))
    .then(importRetire(1)).then(importRetire(3)).then(importComplete(1)).then(importComplete(2)).then(importFinish)
    .then(importAdopt(9)).then(importAdopt(1)).then(importAdopt(2)).then(importServe)
    .then(importDeliver(2))
    .expect(dataTo(imports, 2, "canonical") == 1 and allHold(imports))
  // The same after a second loss that comes before the first recovery is complete.
  run recoveryImportsMailAfterTwoLossesTest = commits(
    imports1(recoveryScans(mailAfterTheLoss(recoveryScans(startImport(CANONICAL_MAIL).then(importLoseBucket))))).then(importStoreCopy(2)).then(importStage(2)))
    .expect(imports.losses == 2 and imports.bucket.lease == "active" and allHold(imports))

  // Every mark is lost, and an imported original is gone before its deadline: that alone proves the
  // lease. The older original beside it is retired under the recovery's own mark.
  run recoveryProvesTheLeaseByAGoneOriginalTest = commits(
    recoveryScans(finishedMoveOfTwo.then(importLoseBucket).then(importLoseStream(1))).then(importStage(1)))
    .then(importRetire(1)).then(importComplete(1)).then(importFinish)
    .then(importAdopt(1)).then(importAdopt(2)).then(importServe)
    .then(importDeliver(1))
    .then(importDeliver(2))
    .expect(dataTo(imports, 1, "canonical") == 1 and dataTo(imports, 2, "canonical") == 1 and allHold(imports))

  // An aborted move with every original there: no lease, one delivery on the old path, and no notice
  // for a stage that is known to be aborted.
  run recoveryKeepsNoLeaseAfterAnAbortTest = takesATurn(keepsNoLease(recoveryScans(abortedMove.then(importLoseBucket))))
    .then(importOldForward(1))
    .then(importOldDeliver(5))
    .expect(imports.bucket.lease == "absent" and imports.bucket.records == Map() and dataTo(imports, 1, "old") == 1 and allHold(imports))

  // An original that only a former holder's subject keeps counts as present.
  run formerHoldersForwardCountsAsPresentTest =
    keepsNoLease(recoveryScans(aborts(imports1(moveScans(startImport(framesOf([forwardFrame(1, 2, 0)]))))).then(importLoseBucket)))
      .expect(imports.bucket.lease == "absent" and imports.events.length() == 0 and allHold(imports))

  // A stage whose past nobody can tell is delivered to nobody, and its sender gets one lost notice at
  // the deadline: the stream lost its newest part, no recovery record vouches for it, or the stage is
  // older than 72 hours. A crash after the recovery leaves the debt in its record.
  run lostAtTheDeadline(before: bool): bool = before
    .then(importOwe(1))
    .then(importUnguard)
    .then(importResume)
    .then(importLose(1))
    .then(importTell(1))
    .expect(noticesTo(imports, 1) == 1 and dataTo(imports, 1, "canonical") == 0 and allHold(imports))
  run bothWindowsPass(before: bool): bool = before.then(importAge(1)).then(importAge(1))
  run lostStreamOwesOneNoticeTest = lostAtTheDeadline(recoveryScans(bothWindowsPass(finishedMove.then(importLoseBucket).then(importLoseStream(2)))))
  run missingRecordOwesOneNoticeTest = lostAtTheDeadline(
    recoveryScans(bothWindowsPass(aborts(imports1(moveScans(startImport({ ...ONE_KEPT, vouched: false })))).then(importLoseBucket))))
  run oldStageOwesOneNoticeTest = lostAtTheDeadline(
    recoveryScans(bothWindowsPass(abortedMove).then(importAgeCopy(1)).then(importAgeCopy(1)).then(importLoseBucket)))

  // An exact end notice that the search finds prevents another.
  run endedStageOwesNoSecondNoticeTest = keptEnds(keepsNoLease(recoveryScans(abortedMove.then(importLoseStream(1))).then(importOwe(1))))
    .then(importAge(1))
    .then(importLose(1))
    .expect(outcome.result == "ended" and not(imports.bucket.records.get(1).owed) and noticesTo(imports, 1) == 1 and allHold(imports))

  // An aborted stage whose original the old path ended is not reused, blocks nothing and causes no
  // notice, and later mail is delivered and settled. A crash between its removals changes nothing.
  run laterMailAfterAnEndedStage = takesATurn(keptEnds(abortedMove)).then(importOldKeep).then(importOldRelease)
  run abortedStageOfAnEndedOriginalGoesTest = commits(moveScans(laterMailAfterAnEndedStage)
    .then(importStoreCopy(2)).then(importStage(2))
    .then(importDisposeCopy(1)).then(importCrash(false)).then(importFence).then(importReadLog(true)).then(importReadLanes(true)).then(importDisposeKeys))
    .then(importRetire(7)).then(importComplete(2)).then(importFinish)
    .then(importDeliver(2))
    .then(importDecide(2, "handled"))
    .expect(dataTo(imports, 1, "canonical") == 0 and noticesTo(imports, 1) == 1 and imports.bucket.watermark == 1 and allHold(imports))

  // The next move commits over no stage that it does not take.
  run importCommitsOverNoStageLeftTest = refusesImport(
    moveScans(laterMailAfterAnEndedStage).then(importStoreCopy(2)).then(importStage(2)), "importCommit", 0, importCommit)

  // A proved lease beside an aborted stage: the old path ended the stage's original, no commit mark
  // follows that notice, and its record is lost. The recovery removes the copy.
  run endedStageBesideAGoneOriginal =
    recoveryScans(aborts(moveScans(laterMailAfterAnEndedStage).then(importStoreCopy(2)).then(importStage(2)))
      .then(importLoseBucket).then(importLoseStream(4)))
  run provedRecoveryRemovesAnEndedStageTest = commits(endedStageBesideAGoneOriginal.then(importDisposeCopy(1)))
    .then(importFinish).then(importAdopt(2)).then(importServe)
    .then(importDeliver(2))
    .expect(dataTo(imports, 1, "canonical") == 0 and dataTo(imports, 2, "canonical") == 1 and allHold(imports))

  // The other history: the old path ended the first attempt before the move, which imported the later
  // one, committed and retired it. Its mark follows the notice, so the copy stays, though its record
  // is lost and the later attempt aged out. Its sender is told of the expiry.
  run provedRecoveryKeepsACommittedCopyTest = commits(rebuilt(liveAttemptImported
    .then(importAge(3)).then(importAge(1)).then(importAge(3)).then(importDrop(3))))
    .then(importFinish).then(importAdopt(1)).then(importServe)
    .then(importDecide(1, "expired"))
    .then(importTell(1))
    .expect(imports.copies.keys() == Set(1) and noticesTo(imports, 1) == 2 and allHold(imports))

  // Open counterexample to allAccounted. The old path ended message 1's first attempt at 4 and then
  // kept the message again; a move imported that later attempt and message 2, committed, marked and
  // finished. The bucket is lost, and the stream loses what it stored after 4: the later attempt,
  // message 2's original and the commit mark. Message 2's gone original proves the lease, and no mark
  // is left to follow the notice, so the recovery removes the committed copy of message 1, which
  // nobody received.
  run bothMovedAfterAnEnd = commits(imports1(moveScans(startImport({
    ...NO_IMPORTS,
    frames: Map(1 -> keptFrame(1, 1), 5 -> keptFrame(1, 0), 6 -> keptFrame(2, 0)), ends: Map(1 -> 4), tail: 6,
    events: [{ kind: "notice", path: "old", message: 1, of: Set(1), told: Set(), granted: false }],
  }))).then(importStoreCopy(2)).then(importStage(2)))
    .then(importRetire(5)).then(importRetire(6)).then(importComplete(1)).then(importComplete(2)).then(importFinish)
  run lostMarkRemovesACommittedCopyTest = recoveryScans(bothMovedAfterAnEnd.then(importLoseBucket).then(importLoseStream(4)))
    .expect(imports.copies.keys() == Set(1, 2) and leaseProved(imports) and allHold(imports))
    .then(importDisposeCopy(1))
    .expect(imports.copies.keys() == Set(2) and not(allAccounted(imports)))

  // While the later attempt still stands, the recovery joins it to the copy, which comes once.
  run provedRecoveryJoinsALiveAttemptTest = commits(rebuilt(liveAttemptImported).then(importStage(1)))
    .then(importRetire(3)).then(importComplete(1)).then(importFinish).then(importAdopt(1)).then(importServe)
    .then(importDeliver(1))
    .expect(imports.mail == 1 and dataTo(imports, 1, "canonical") == 1 and allHold(imports))

  // A message that its holder only read on the old path can come once more.
  run readOriginalIsImportedAgainTest = commits(imports1(moveScans(startImport(framesOf([forwardFrame(1, 1, 0)])).then(importOldDeliver(1)))))
    .then(importRetire(1)).then(importComplete(1)).then(importFinish)
    .then(importDeliver(1))
    .expect(dataTo(imports, 1, "old") == 1 and dataTo(imports, 1, "canonical") == 1 and allHold(imports))

  // A later move takes a stage of unknown past into normal delivery: after its commit the debt is gone
  // and no lost notice follows. An abort leaves the debt.
  run uncertainStage = keepsNoLease(recoveryScans(abortedMove.then(importLoseStream(1))).then(importOwe(1)))
  run laterMoveStagesTheDebt = moveScans(uncertainStage).then(importStage(1))
  run laterMoveTakesAnUncertainStageTest = commits(laterMoveStagesTheDebt)
    .then(importRetire(1)).then(importComplete(1)).then(importFinish)
    .then(importDeliver(1)).then(importDecide(1, "handled"))
    .then(importAge(1)).then(importAge(1))
    .expect(toLose(imports) == Set() and noticesTo(imports, 1) == 0 and allHold(imports))
  run abortKeepsAnUncertainStageTest = aborts(laterMoveStagesTheDebt)
    .expect(imports.bucket.records.get(1).debt and allHold(imports))
  // A move that does not take it removes the copy and keeps the debt.
  run debtOutlivesDisposalTest = commits(moveScans(keptEnds(uncertainStage)).then(importDisposeCopy(1)).then(importDisposeKeys))
    .then(importFinish)
    .expect(imports.copies == Map() and imports.bucket.records.get(1).debt and allHold(imports))

  // The loss decision and the commit have one winner. A loss that comes first is never revived: the
  // original joins it.
  run lossBeatsTheCommitTest = commits(laterMoveStagesTheDebt.then(importAge(1)).then(importAge(1)).then(importLose(1)))
    .then(importTell(1))
    .expect(imports.bucket.records.get(1).decision == "lost" and undecidedMail(imports) == Set() and noticesTo(imports, 1) == 1)
    .then(importRetire(1)).then(importComplete(1)).then(importFinish)
    .expect(undecidedMail(imports) == Set() and allHold(imports))
  run commitBeatsTheLossTest = commits(laterMoveStagesTheDebt.then(importAge(1)).then(importAge(1)))
    .expect(toLose(imports) == Set())
    .then(importRetire(1)).then(importComplete(1))
    .expect(outcome.result == "expired")
    .then(importFinish).then(importTell(1))
    .expect(noticesTo(imports, 1) == 1 and allHold(imports))

  // An earlier Active lease comes back after an interval in which the old path accepted mail. The
  // recovery first finishes the import that this lease carries, then imports the interval's mail
  // under its own activation and mark.
  run restoredWithIntervalMail = takesATurn(committedMove.then(importSnapshot).then(importLoseBucket)).then(importOldKeep).then(importOldRelease)
    .then(importRestoreBucket)
  run restoredLeaseImportsTheIntervalsMailTest = commits(scans(restoredWithIntervalMail
    .then(importFence).then(importRestage).then(importMark)
    .then(importRetire(1)).then(importComplete(1)).then(importFinish))
    .then(importStage(1)).then(importStoreCopy(2)).then(importStage(2)))
    .then(importRetire(4)).then(importComplete(1)).then(importComplete(2)).then(importFinish).then(importAdopt(2)).then(importServe)
    .then(importDeliver(1))
    .then(importDeliver(2))
    .expect(dataTo(imports, 1, "canonical") == 1 and dataTo(imports, 2, "canonical") == 1 and allHold(imports))
  run restoredLeaseRetiresOnlyAfterItsMarkTest = refusesImport(restoredWithIntervalMail.then(importFence).then(importRestage), "importRetire", 1, importRetire(1))
  // The bucket comes back from a copy that holds the stages of a move that committed after it. The
  // mark shows the commit, so the recovery takes them over and removes none.
  run recoveryTakesAMarkedStageTest = commits(recoveryScans(commits(imports1(moveScans(startImport(ONE_KEPT))).then(importSnapshot))
    .then(importRetire(1)).then(importComplete(1)).then(importFinish)
    .then(importRestoreBucket))
    .then(importRestage))
    .expect(imports.copies.keys() == Set(1) and imports.bucket.records.get(1).staged == 2)
    .then(importRetire(1)).then(importComplete(1)).then(importFinish).then(importServe)
    .then(importDeliver(1))
    .expect(dataTo(imports, 1, "canonical") == 1 and allHold(imports))
  // With no original and no pending import the recovery writes neither.
  run restoredLeaseWithNothingToImportTest = scans(moveScans(startImport(framesOf([]))).then(importCommit).then(importMark).then(importFinish)
    .then(importSnapshot).then(importRestoreBucket))
    .then(importServe)
    .expect(servingRole(imports) and imports.log.length() == 3 and allHold(imports))

  // Two senders chose one key: the later message stands under its source position. It keeps that
  // identity once the earlier original aged out and the lease and its records are lost, and no second
  // copy is appended.
  run sameKeyMoved = commits(imports1(moveScans(startImport(framesOf([keptFrame(1, 0), { ...keptFrame(2, 0), key: 1 }]))))
    .then(importStoreCopy(2)).then(importStage(2)))
    .then(importRetire(1)).then(importRetire(2)).then(importComplete(1)).then(importComplete(102)).then(importFinish)
  run collisionTargetKeepsItsIdentityTest = commits(rebuilt(sameKeyMoved
    .then(importDeliver(1)).then(importDecide(1, "handled")).then(importSweep(1))
    .then(importAge(1)).then(importAge(1)).then(importDrop(1)))
    .then(importStage(2)))
    .expect(imports.copies.keys() == Set(102) and imports.mail == 2 and allHold(imports))

  // An original whose keep window and 72 hours both passed without an end notice is imported, and the
  // commit's completion tells its one expiry. It is never mail, also when its bytes go before that.
  run overdueOriginalEndsWithOneNoticeTest = commits(imports1(moveScans(bothWindowsPass(startImport(ONE_KEPT)))))
    .then(importDrop(1))
    .then(importCrash(false))
    .then(importComplete(1))
    .expect(outcome.result == "expired")
    .then(importFinish)
    .then(importTell(1))
    .expect(noticesTo(imports, 1) == 1 and undecidedMail(imports) == Set() and allHold(imports))

  // The old path forwards the kept message to its holder's agent subject inside the keep window, and a
  // move stages the message and aborts at its deadline.
  run forwardedAndStaged = aborts(imports1(moveScans(takesATurn(startImport(ONE_KEPT)).then(importOldForward(1)).then(importOldRelease))))
  // Open counterexample to endIsFinal. The notification stream loses what it stored after the forward,
  // so nobody can tell whether the move committed, and the recovery owes the copy's report. The kept
  // copy's 72 hours end while the forward, which was stored later, still stands: the sender is told
  // that the message is lost, and then its holder reads the forward.
  run stageLossBeforeLiveForwardDeliveryTest = keepsNoLease(recoveryScans(forwardedAndStaged.then(importLoseStream(4))).then(importOwe(1)))
    .then(importAge(1))
    .then(importAge(3))
    .then(importAge(1))
    .then(importLose(1))
    .then(importTell(1))
    .expect(outcome.result == "stored" and allHold(imports))
    .then(importOldDeliver(3))
    .expect(outcome.result == "data" and not(endIsFinal(imports)))
}
