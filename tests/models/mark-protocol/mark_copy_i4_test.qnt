module mark_copy_i4_test {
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

  action fencedApplyWithHeadTest_0 = init
    .then(ownerSuspend("S")).expect(caseMOnlyWithoutHead)
    .then(fanMark).expect(caseMOnlyWithoutHead)
    .then(fanCopy).expect(caseMOnlyWithoutHead)
    .then(takeover).expect(caseMOnlyWithoutHead)
    .then(reconLists).expect(caseMOnlyWithoutHead)
    .then(reconSettle("S")).expect(caseMOnlyWithoutHead)
    .then(reconSettle("T")).expect(caseMOnlyWithoutHead)
    .then(plainFinishes).expect(caseMOnlyWithoutHead)
  run fencedApplyWithHeadTest = fencedApplyWithHeadTest_0
    .then(fanDecide("S")).expect(caseMOnlyWithoutHead)
    .then(fanCopy).expect(caseMOnlyWithoutHead)
    .then(fanRecord).expect(caseMOnlyWithoutHead)
    .then(fanAnswer).expect(caseMOnlyWithoutHead)
    .expect(rec("S").has and not(rec("S").ended) and fencedApplyLanded)

  action fencedCaseMWithoutHeadTest_0 = init
    .then(ownerSuspend("S")).expect(appliedOnlyLive)
    .then(fanMark).expect(appliedOnlyLive)
    .then(fanCopy).expect(appliedOnlyLive)
    .then(headRetires("S")).expect(appliedOnlyLive)
    .then(takeover).expect(appliedOnlyLive)
    .then(reconLists).expect(appliedOnlyLive)
    .then(reconSettle("S")).expect(appliedOnlyLive)
    .then(reconSettle("T")).expect(appliedOnlyLive)
  run fencedCaseMWithoutHeadTest = fencedCaseMWithoutHeadTest_0
    .then(plainFinishes).expect(appliedOnlyLive)
    .then(fanDecide("S")).expect(appliedOnlyLive)
    .then(fanCopy).expect(appliedOnlyLive)
    .then(fanRecord).expect(appliedOnlyLive)
    .then(fanAnswer).expect(appliedOnlyLive)
    .expect(rec("S").ended and rec("S").kind == "m")

  run retirePreventsLaterMarkTest = init
    .then(ownerSuspend("S")).expect(retiredHasNoMark)
    .then(moveBack("S")).expect(retiredHasNoMark)
    .then(retireAnswersDone("S")).expect(retiredHasNoMark)
    .then(fanMark).expect(retiredHasNoMark)
    .then(maybeCopy).expect(retiredHasNoMark)
    .then(maybeRecord).expect(retiredHasNoMark)
    .expect(retiredHasNoMark)

  run retireWaitsForCurrentPutTest = init
    .then(ownerSuspend("S")).expect(retiredHasNoMark)
    .then(fanMark).expect(retiredHasNoMark)
    .then(fanCopy).expect(retiredHasNoMark)
    .then(moveBack("S")).expect(retiredHasNoMark)
    .then(retireAttempt("S")).expect(retiredHasNoMark)
    .then(fanRecord).expect(retiredHasNoMark)
    .expect(retiredHasNoMark)

  action retireWaitsForDeposedPutTest_0 = init
    .then(ownerSuspend("S")).expect(retiredHasNoMark)
    .then(fanMark).expect(retiredHasNoMark)
    .then(fanCopy).expect(retiredHasNoMark)
    .then(takeover).expect(retiredHasNoMark)
    .then(reconLists).expect(retiredHasNoMark)
    .then(reconSettle("S")).expect(retiredHasNoMark)
    .then(reconSettle("T")).expect(retiredHasNoMark)
    .then(plainFinishes).expect(retiredHasNoMark)
  run retireWaitsForDeposedPutTest = retireWaitsForDeposedPutTest_0
    .then(moveBack("S")).expect(retiredHasNoMark)
    .then(retireAttempt("S")).expect(retiredHasNoMark)
    .then(land("S")).expect(retiredHasNoMark)
    .expect(retiredHasNoMark)

  run retireDecidesAfterHeadsRetireTest = init
    .then(ownerSuspend("S")).expect(retiredHasNoMark)
    .then(retireArrives("S")).expect(retiredHasNoMark)
    .then(fanMark).expect(retiredHasNoMark)
    .then(fanCopy).expect(retiredHasNoMark)
    .then(fanRecord).expect(retiredHasNoMark)
    .then(retireLands("S")).expect(retiredHasNoMark)
    .expect(retiredHasNoMark)

  action restoreSameNOverwriteTest_0 = init
    .then(ownerSuspend("S")).expect(retiredHasNoMark)
    .then(fanMark).expect(retiredHasNoMark)
    .then(fanCopy).expect(retiredHasNoMark)
    .then(fanRecord).expect(retiredHasNoMark)
    .then(fanAnswer).expect(retiredHasNoMark)
    .then(hear("S")).expect(retiredHasNoMark)
    .then(takeBackup).expect(retiredHasNoMark)
    .then(retireArrives("S")).expect(retiredHasNoMark)
  action restoreSameNOverwriteTest_1 = restoreSameNOverwriteTest_0
    .then(retireLands("S")).expect(retiredHasNoMark)
    .then(fanRetire("S")).expect(retiredHasNoMark)
    .then(fanCopy).expect(retiredHasNoMark)
    .then(fanRecord).expect(retiredHasNoMark)
    .then(fanAnswer).expect(retiredHasNoMark)
    .then(retireAnswersDone("S")).expect(retiredHasNoMark)
    .then(wholeRestore).expect(retiredHasNoMark)
    .then(fanStarts).expect(retiredHasNoMark)
  run restoreSameNOverwriteTest = restoreSameNOverwriteTest_1
    .then(reconSettle("S")).expect(retiredHasNoMark)
    .then(reconSettle("T")).expect(retiredHasNoMark)
    .then(reconNextPass).expect(retiredHasNoMark)
    .then(reconSettle("S")).expect(retiredHasNoMark)
    .then(reconSettle("T")).expect(retiredHasNoMark)
    .then(reconFinishes).expect(retiredHasNoMark)
    .then(restoreOverwriteAttempt("S")).expect(retiredHasNoMark)
    .expect(retiredHasNoMark)
}
