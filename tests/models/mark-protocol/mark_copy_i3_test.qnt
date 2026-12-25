module mark_copy_i3_test {
  import mark_copy.* from "./mark_copy"
  action hear(s: str): bool = all {
    w.lane.exists(a => a.s == s),
    nondet a = w.lane.filter(a => a.s == s).oneOf()
    ownerHears(a),
  }
  action land(s: str): bool = all {
    w.flights.exists(f => f.s == s),
    nondet f = w.flights.filter(f => f.s == s).oneOf()
    flightLands(f),
  }
  action resolve(s: str): bool = all {
    w.flights.exists(f => f.s == s),
    nondet f = w.flights.filter(f => f.s == s).oneOf()
    any { flightLands(f), flightRefused(f) },
  }
  action lose(s: str): bool = all {
    w.flights.exists(f => f.s == s),
    nondet f = w.flights.filter(f => f.s == s).oneOf()
    flightLost(f),
  }
  action check(p: bool): bool = all { p, emit(A("check", "", 0), w, gh) }
  action replayB(s: str): bool = all {
    nondet e = rec(s).priorEnds.filter(e => e.s == s and e.kind == "b").oneOf()
    replayEnd(e),
  }
  action retireAttempt(s: str): bool = any { retireAnswersDone(s), check(not(w.retireDone.contains(s))) }
  action maybeCopy: bool = any { fanCopy, check(not(w.fo.work.has)) }
  action maybeRecord: bool = any { fanRecord, check(not(w.fo.work.has)) }
  action restoreOverwriteAttempt(s: str): bool = any {
    postRestoreOverwrite(s), check(not(faultIs("restore-same-n-overwrite"))),
  }

  action fanoutRepairKeepsDeletedTest_0 = init
    .then(ownerSuspend("S")).expect(tombstoneHolds)
    .then(fanMark).expect(tombstoneHolds)
    .then(fanCopy).expect(tombstoneHolds)
    .then(fanRecord).expect(tombstoneHolds)
    .then(fanAnswer).expect(tombstoneHolds)
    .then(hear("S")).expect(tombstoneHolds)
    .then(ownerEnd("S")).expect(tombstoneHolds)
    .then(fanEnd("S", "own")).expect(tombstoneHolds)
  action fanoutRepairKeepsDeletedTest_1 = fanoutRepairKeepsDeletedTest_0
    .then(fanCopy).expect(tombstoneHolds)
    .then(fanRecord).expect(tombstoneHolds)
    .then(fanAnswer).expect(tombstoneHolds)
    .then(hear("S")).expect(tombstoneHolds)
    .then(takeBackup).expect(tombstoneHolds)
    .then(tick).expect(tombstoneHolds)
    .then(tick).expect(tombstoneHolds)
    .then(tick).expect(tombstoneHolds)
  action fanoutRepairKeepsDeletedTest_2 = fanoutRepairKeepsDeletedTest_1
    .then(tick).expect(tombstoneHolds)
    .then(fanEndKeyGoes("S", "own")).expect(tombstoneHolds)
    .then(fanDelete("S")).expect(tombstoneHolds)
    .then(fanCopy).expect(tombstoneHolds)
    .then(fanRecord).expect(tombstoneHolds)
    .then(repairFanout).expect(tombstoneHolds)
    .then(fanStarts).expect(tombstoneHolds)
    .then(reconSettle("S")).expect(tombstoneHolds)
  run fanoutRepairKeepsDeletedTest = fanoutRepairKeepsDeletedTest_2
    .then(reconSettle("T")).expect(tombstoneHolds)
    .then(reconNextPass).expect(tombstoneHolds)
    .then(reconSettle("S")).expect(tombstoneHolds)
    .then(reconSettle("T")).expect(tombstoneHolds)
    .then(reconFinishes).expect(tombstoneHolds)
    .expect(not(rec("S").has) and cpy("S").key == "tomb")

  action tombstoneFanoutAloneTest_0 = init
    .then(ownerSuspend("S")).expect(believedMarkStands)
    .then(fanMark).expect(believedMarkStands)
    .then(fanCopy).expect(believedMarkStands)
    .then(fanRecord).expect(believedMarkStands)
    .then(fanAnswer).expect(believedMarkStands)
    .then(hear("S")).expect(believedMarkStands)
    .then(ownerEnd("S")).expect(believedMarkStands)
    .then(fanEnd("S", "own")).expect(believedMarkStands)
  action tombstoneFanoutAloneTest_1 = tombstoneFanoutAloneTest_0
    .then(fanCopy).expect(believedMarkStands)
    .then(fanRecord).expect(believedMarkStands)
    .then(fanAnswer).expect(believedMarkStands)
    .then(hear("S")).expect(believedMarkStands)
    .then(tick).expect(believedMarkStands)
    .then(tick).expect(believedMarkStands)
    .then(tick).expect(believedMarkStands)
    .then(tick).expect(believedMarkStands)
  action tombstoneFanoutAloneTest_2 = tombstoneFanoutAloneTest_1
    .then(fanEndKeyGoes("S", "own")).expect(believedMarkStands)
    .then(fanDelete("S")).expect(believedMarkStands)
    .then(fanCopy).expect(believedMarkStands)
    .then(fanRecord).expect(believedMarkStands)
    .then(takeBackup).expect(believedMarkStands)
    .then(tick).expect(believedMarkStands)
    .then(tick).expect(believedMarkStands)
    .then(tick).expect(believedMarkStands)
  action tombstoneFanoutAloneTest_3 = tombstoneFanoutAloneTest_2
    .then(tick).expect(believedMarkStands)
    .then(fanTombGoes("S")).expect(believedMarkStands)
    .then(ownerSuspend("S")).expect(believedMarkStands)
    .then(fanMark).expect(believedMarkStands)
    .then(fanCopy).expect(believedMarkStands)
    .then(fanRecord).expect(believedMarkStands)
    .then(fanAnswer).expect(believedMarkStands)
    .then(hear("S")).expect(believedMarkStands)
  run tombstoneFanoutAloneTest = tombstoneFanoutAloneTest_3
    .then(repairFanout).expect(believedMarkStands)
    .then(fanStarts).expect(believedMarkStands)
    .then(reconSettle("S")).expect(believedMarkStands)
    .then(reconSettle("T")).expect(believedMarkStands)
    .then(reconNextPass).expect(believedMarkStands)
    .then(reconSettle("S")).expect(believedMarkStands)
    .then(reconSettle("T")).expect(believedMarkStands)
    .then(reconFinishes).expect(believedMarkStands)
    .expect(rec("S").has and rec("S").n == 2 and agree(rec("S"), cpy("S")) and believed("S"))

  action fanoutRepairInsideMarksReconcileTest_0 = init
    .then(ownerSuspend("S")).expect(tombstoneHolds)
    .then(fanMark).expect(tombstoneHolds)
    .then(fanCopy).expect(tombstoneHolds)
    .then(fanRecord).expect(tombstoneHolds)
    .then(fanAnswer).expect(tombstoneHolds)
    .then(hear("S")).expect(tombstoneHolds)
    .then(ownerEnd("S")).expect(tombstoneHolds)
    .then(fanEnd("S", "own")).expect(tombstoneHolds)
  action fanoutRepairInsideMarksReconcileTest_1 = fanoutRepairInsideMarksReconcileTest_0
    .then(fanCopy).expect(tombstoneHolds)
    .then(fanRecord).expect(tombstoneHolds)
    .then(fanAnswer).expect(tombstoneHolds)
    .then(hear("S")).expect(tombstoneHolds)
    .then(tick).expect(tombstoneHolds)
    .then(takeBackup).expect(tombstoneHolds)
    .then(tick).expect(tombstoneHolds)
    .then(tick).expect(tombstoneHolds)
  action fanoutRepairInsideMarksReconcileTest_2 = fanoutRepairInsideMarksReconcileTest_1
    .then(tick).expect(tombstoneHolds)
    .then(fanEndKeyGoes("S", "own")).expect(tombstoneHolds)
    .then(fanDelete("S")).expect(tombstoneHolds)
    .then(fanCopy).expect(tombstoneHolds)
    .then(fanRecord).expect(tombstoneHolds)
    .then(repairMarks).expect(tombstoneHolds)
    .then(fanStarts).expect(tombstoneHolds)
    .then(reconSettle("S")).expect(tombstoneHolds)
  action fanoutRepairInsideMarksReconcileTest_3 = fanoutRepairInsideMarksReconcileTest_2
    .then(reconSettle("T")).expect(tombstoneHolds)
    .then(repairFanout).expect(tombstoneHolds)
    .then(fanStarts).expect(tombstoneHolds)
    .then(reconSettle("S")).expect(tombstoneHolds)
    .then(reconSettle("T")).expect(tombstoneHolds)
    .then(reconNextPass).expect(tombstoneHolds)
    .then(reconSettle("S")).expect(tombstoneHolds)
    .then(reconSettle("T")).expect(tombstoneHolds)
  run fanoutRepairInsideMarksReconcileTest = fanoutRepairInsideMarksReconcileTest_3
    .then(reconFinishes).expect(tombstoneHolds)
    .expect(rec("S").has and rec("S").ended and gh.copyLost.contains("S") and reconDeletedRecord)

  action replayOverLiveCopyTest_0 = init
    .then(ownerSuspend("S")).expect(priorKeepsTombstone)
    .then(fanMark).expect(priorKeepsTombstone)
    .then(fanCopy).expect(priorKeepsTombstone)
    .then(fanRecord).expect(priorKeepsTombstone)
    .then(fanAnswer).expect(priorKeepsTombstone)
    .then(hear("S")).expect(priorKeepsTombstone)
    .then(ownerEnd("S")).expect(priorKeepsTombstone)
    .then(fanEnd("S", "own")).expect(priorKeepsTombstone)
  action replayOverLiveCopyTest_1 = replayOverLiveCopyTest_0
    .then(fanCopy).expect(priorKeepsTombstone)
    .then(fanRecord).expect(priorKeepsTombstone)
    .then(fanAnswer).expect(priorKeepsTombstone)
    .then(hear("S")).expect(priorKeepsTombstone)
    .then(tick).expect(priorKeepsTombstone)
    .then(tick).expect(priorKeepsTombstone)
    .then(tick).expect(priorKeepsTombstone)
    .then(tick).expect(priorKeepsTombstone)
  action replayOverLiveCopyTest_2 = replayOverLiveCopyTest_1
    .then(fanEndKeyGoes("S", "own")).expect(priorKeepsTombstone)
    .then(fanDelete("S")).expect(priorKeepsTombstone)
    .then(fanCopy).expect(priorKeepsTombstone)
    .then(fanRecord).expect(priorKeepsTombstone)
    .then(headRetires("S")).expect(priorKeepsTombstone)
    .then(sessionReturns("S")).expect(priorKeepsTombstone)
    .then(ownerSuspend("S")).expect(priorKeepsTombstone)
    .then(fanMark).expect(priorKeepsTombstone)
  run replayOverLiveCopyTest = replayOverLiveCopyTest_2
    .then(fanCopy).expect(priorKeepsTombstone)
    .then(takeover).expect(priorKeepsTombstone)
    .then(fanMark).expect(priorKeepsTombstone)
    .then(fills).expect(priorKeepsTombstone)
    .then(fanCopy).expect(priorKeepsTombstone)
    .then(fanRecord).expect(priorKeepsTombstone)
    .then(fanWriteBack).expect(priorKeepsTombstone)
    .expect(cpy("S").key == "tomb" and cpy("S").g == 1 and cpy("S").n == 1 and not(rec("S").has) and w.flights != Set())

  action fanoutRepairAfterMarksRepairTest_0 = init
    .then(ownerSuspend("S")).expect(tombstoneHolds)
    .then(fanMark).expect(tombstoneHolds)
    .then(fanCopy).expect(tombstoneHolds)
    .then(fanRecord).expect(tombstoneHolds)
    .then(fanAnswer).expect(tombstoneHolds)
    .then(hear("S")).expect(tombstoneHolds)
    .then(ownerEnd("S")).expect(tombstoneHolds)
    .then(fanEnd("S", "own")).expect(tombstoneHolds)
  action fanoutRepairAfterMarksRepairTest_1 = fanoutRepairAfterMarksRepairTest_0
    .then(fanCopy).expect(tombstoneHolds)
    .then(fanRecord).expect(tombstoneHolds)
    .then(fanAnswer).expect(tombstoneHolds)
    .then(hear("S")).expect(tombstoneHolds)
    .then(tick).expect(tombstoneHolds)
    .then(takeBackup).expect(tombstoneHolds)
    .then(tick).expect(tombstoneHolds)
    .then(tick).expect(tombstoneHolds)
  action fanoutRepairAfterMarksRepairTest_2 = fanoutRepairAfterMarksRepairTest_1
    .then(tick).expect(tombstoneHolds)
    .then(fanEndKeyGoes("S", "own")).expect(tombstoneHolds)
    .then(fanDelete("S")).expect(tombstoneHolds)
    .then(fanCopy).expect(tombstoneHolds)
    .then(fanRecord).expect(tombstoneHolds)
    .then(repairMarks).expect(tombstoneHolds)
    .then(fanStarts).expect(tombstoneHolds)
    .then(reconSettle("S")).expect(tombstoneHolds)
  action fanoutRepairAfterMarksRepairTest_3 = fanoutRepairAfterMarksRepairTest_2
    .then(reconSettle("T")).expect(tombstoneHolds)
    .then(reconNextPass).expect(tombstoneHolds)
    .then(reconSettle("S")).expect(tombstoneHolds)
    .then(reconSettle("T")).expect(tombstoneHolds)
    .then(reconFinishes).expect(tombstoneHolds)
    .then(ownerRepublish("S", true)).expect(tombstoneHolds)
    .then(ownerRepublish("T", true)).expect(tombstoneHolds)
    .then(repairFanout).expect(tombstoneHolds)
  run fanoutRepairAfterMarksRepairTest = fanoutRepairAfterMarksRepairTest_3
    .then(fanStarts).expect(tombstoneHolds)
    .then(reconSettle("S")).expect(tombstoneHolds)
    .then(reconSettle("T")).expect(tombstoneHolds)
    .then(reconNextPass).expect(tombstoneHolds)
    .then(reconSettle("S")).expect(tombstoneHolds)
    .then(reconSettle("T")).expect(tombstoneHolds)
    .then(reconFinishes).expect(tombstoneHolds)
    .expect(not(rec("S").has) and cpy("S").key == "tomb" and not(own("S").wake) and not(own("T").wake) and reconDeletedRecord)

  action marksRepairDeletesRestoredTest_0 = init
    .then(ownerSuspend("S")).expect(allInvariants)
    .then(fanMark).expect(allInvariants)
    .then(fanCopy).expect(allInvariants)
    .then(fanRecord).expect(allInvariants)
    .then(fanAnswer).expect(allInvariants)
    .then(hear("S")).expect(allInvariants)
    .then(ownerEnd("S")).expect(allInvariants)
    .then(fanEnd("S", "own")).expect(allInvariants)
  action marksRepairDeletesRestoredTest_1 = marksRepairDeletesRestoredTest_0
    .then(fanCopy).expect(allInvariants)
    .then(fanRecord).expect(allInvariants)
    .then(fanAnswer).expect(allInvariants)
    .then(hear("S")).expect(allInvariants)
    .then(tick).expect(allInvariants)
    .then(takeBackup).expect(allInvariants)
    .then(tick).expect(allInvariants)
    .then(tick).expect(allInvariants)
  action marksRepairDeletesRestoredTest_2 = marksRepairDeletesRestoredTest_1
    .then(tick).expect(allInvariants)
    .then(fanEndKeyGoes("S", "own")).expect(allInvariants)
    .then(fanDelete("S")).expect(allInvariants)
    .then(fanCopy).expect(allInvariants)
    .then(fanRecord).expect(allInvariants)
    .then(repairMarks).expect(allInvariants)
    .then(fanStarts).expect(allInvariants)
    .then(reconSettle("S")).expect(allInvariants)
  action marksRepairDeletesRestoredTest_3 = marksRepairDeletesRestoredTest_2
    .then(reconSettle("T")).expect(allInvariants)
    .then(reconNextPass).expect(allInvariants)
    .then(reconSettle("S")).expect(allInvariants)
    .then(reconSettle("T")).expect(allInvariants)
    .then(reconFinishes).expect(allInvariants)
    .then(headRetires("S")).expect(allInvariants)
    .then(sessionReturns("S")).expect(allInvariants)
    .then(ownerSuspend("S")).expect(allInvariants)
  run marksRepairDeletesRestoredTest = marksRepairDeletesRestoredTest_3
    .then(fanMark).expect(allInvariants)
    .then(fanCopy).expect(allInvariants)
    .then(fanRecord).expect(allInvariants)
    .then(fanAnswer).expect(allInvariants)
    .then(hear("S")).expect(allInvariants)
    .expect(rec("S").g == 2 and rec("S").n == 1 and not(rec("S").ended) and reconDeletedRecord)
}
