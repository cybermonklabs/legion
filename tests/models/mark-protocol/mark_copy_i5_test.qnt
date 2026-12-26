module mark_copy_i5_test {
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

  action fanoutRepairRaiseBackTest_0 = init
    .then(ownerSuspend("S")).expect(refusedNotForward)
    .then(fanMark).expect(refusedNotForward)
    .then(fanCopy).expect(refusedNotForward)
    .then(fanRecord).expect(refusedNotForward)
    .then(fanAnswer).expect(refusedNotForward)
    .then(hear("S")).expect(refusedNotForward)
    .then(ownerEnd("S")).expect(refusedNotForward)
    .then(fanEnd("S", "own")).expect(refusedNotForward)
  action fanoutRepairRaiseBackTest_1 = fanoutRepairRaiseBackTest_0
    .then(fanCopy).expect(refusedNotForward)
    .then(fanRecord).expect(refusedNotForward)
    .then(fanAnswer).expect(refusedNotForward)
    .then(hear("S")).expect(refusedNotForward)
    .then(ownerSuspend("S")).expect(refusedNotForward)
    .then(fills).expect(refusedNotForward)
    .then(fanMark).expect(refusedNotForward)
    .then(fanCopy).expect(refusedNotForward)
  action fanoutRepairRaiseBackTest_2 = fanoutRepairRaiseBackTest_1
    .then(takeBackup).expect(refusedNotForward)
    .then(fanRecord).expect(refusedNotForward)
    .then(fanWriteBack).expect(refusedNotForward)
    .then(roomFrees).expect(refusedNotForward)
    .then(repairFanout).expect(refusedNotForward)
    .then(fanStarts).expect(refusedNotForward)
    .then(reconSettle("S")).expect(refusedNotForward)
    .then(reconSettle("T")).expect(refusedNotForward)
  run fanoutRepairRaiseBackTest = fanoutRepairRaiseBackTest_2
    .then(reconNextPass).expect(refusedNotForward)
    .then(reconSettle("S")).expect(refusedNotForward)
    .then(reconSettle("T")).expect(refusedNotForward)
    .then(reconFinishes).expect(refusedNotForward)
    .expect(rec("S").n == 1 and rec("S").ended and agree(rec("S"), cpy("S")))

  action fanoutRepairRewritesCopiesTest_0 = init
    .then(takeBackup).expect(settledAgree)
    .then(ownerSuspend("S")).expect(settledAgree)
    .then(fanMark).expect(settledAgree)
    .then(fanCopy).expect(settledAgree)
    .then(fanRecord).expect(settledAgree)
    .then(fanAnswer).expect(settledAgree)
    .then(hear("S")).expect(settledAgree)
    .then(repairFanout).expect(settledAgree)
  run fanoutRepairRewritesCopiesTest = fanoutRepairRewritesCopiesTest_0
    .then(fanStarts).expect(settledAgree)
    .then(reconSettle("S")).expect(settledAgree)
    .then(reconSettle("T")).expect(settledAgree)
    .then(reconNextPass).expect(settledAgree)
    .then(reconSettle("S")).expect(settledAgree)
    .then(reconSettle("T")).expect(settledAgree)
    .then(reconFinishes).expect(settledAgree)
    .expect(agree(rec("S"), cpy("S")) and rec("S").has and not(own("S").wake))

  action coreRewritesCopyTest_0 = init
    .then(ownerSuspend("S")).expect(coreCopyRewritten)
    .then(fanMark).expect(coreCopyRewritten)
    .then(fanCopy).expect(coreCopyRewritten)
    .then(takeover).expect(coreCopyRewritten)
    .then(fanMark).expect(coreCopyRewritten)
    .then(fills).expect(coreCopyRewritten)
    .then(fanCopy).expect(coreCopyRewritten)
    .then(fanRecord).expect(coreCopyRewritten)
  run coreRewritesCopyTest = coreRewritesCopyTest_0
    .then(fanWriteBack).expect(coreCopyRewritten)
    .then(reconLists).expect(coreCopyRewritten)
    .then(reconSettle("S")).expect(coreCopyRewritten)
    .then(reconSettle("T")).expect(coreCopyRewritten)
    .then(plainFinishes).expect(coreCopyRewritten)
    .then(roomFrees).expect(coreCopyRewritten)
    .then(land("S")).expect(coreCopyRewritten)
    .then(fanCopyFromRecord("S")).expect(coreCopyRewritten)
    .expect(agree(rec("S"), cpy("S")))

  run copiesAfterRefusalTest = init
    .then(ownerSuspend("S")).expect(copyNeverWaits)
    .then(fanMark).expect(copyNeverWaits)
    .then(fanCopy).expect(copyNeverWaits)
    .then(fills).expect(copyNeverWaits)
    .then(fanRecord).expect(copyNeverWaits)
    .then(copyMail).expect(copyNeverWaits)
    .expect(copyNeverWaits)

  run checkpointAfterRefusalTest = init
    .then(ownerSuspend("S")).expect(checkpointReleased)
    .then(fanMark).expect(checkpointReleased)
    .then(fanCopy).expect(checkpointReleased)
    .then(fills).expect(checkpointReleased)
    .then(fanRecord).expect(checkpointReleased)
    .expect(checkpointReleased)

  run takeoverWhileWritePendingTest = init
    .then(ownerSuspend("S")).expect(copyNeverWaits)
    .then(fanMark).expect(copyNeverWaits)
    .then(takeover).expect(copyNeverWaits)
    .expect(copyNeverWaits)
}
