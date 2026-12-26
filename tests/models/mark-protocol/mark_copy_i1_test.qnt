module mark_copy_i1_test {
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

  run deposedCopyRefusedTest = init
    .then(ownerSuspend("S")).expect(noDeposedCopy)
    .then(fanMark).expect(noDeposedCopy)
    .then(takeover).expect(noDeposedCopy)
    .then(resolve("S")).expect(noDeposedCopy)
    .expect(w.flights == Set() and cpy("S").key == "none")

  action deposedRecordRefusedTest_0 = init
    .then(ownerSuspend("S")).expect(versionRises)
    .then(fanMark).expect(versionRises)
    .then(fanCopy).expect(versionRises)
    .then(takeover).expect(versionRises)
    .then(reconLists).expect(versionRises)
    .then(reconSettle("S")).expect(versionRises)
    .then(reconSettle("T")).expect(versionRises)
    .then(plainFinishes).expect(versionRises)
  run deposedRecordRefusedTest = deposedRecordRefusedTest_0
    .then(fanDecide("S")).expect(versionRises)
    .then(fanCopy).expect(versionRises)
    .then(fanRecord).expect(versionRises)
    .then(fanAnswer).expect(versionRises)
    .then(resolve("S")).expect(versionRises)
    .expect(rec("S").has and not(rec("S").ended) and w.flights == Set())

  action deposedCopyAfterRestoreTakeoverTest_0 = init
    .then(takeBackup).expect(noDeposedCopy)
    .then(takeover).expect(noDeposedCopy)
    .then(ownerSuspend("T")).expect(noDeposedCopy)
    .then(fanMark).expect(noDeposedCopy)
    .then(repairFanout).expect(noDeposedCopy)
    .then(fanStarts).expect(noDeposedCopy)
    .then(lose("T")).expect(noDeposedCopy)
    .then(reconSettle("S")).expect(noDeposedCopy)
  run deposedCopyAfterRestoreTakeoverTest = deposedCopyAfterRestoreTakeoverTest_0
    .then(reconSettle("T")).expect(noDeposedCopy)
    .then(reconNextPass).expect(noDeposedCopy)
    .then(reconSettle("S")).expect(noDeposedCopy)
    .then(reconSettle("T")).expect(noDeposedCopy)
    .then(reconFinishes).expect(noDeposedCopy)
    .then(fanMark).expect(noDeposedCopy)
    .then(takeover).expect(noDeposedCopy)
    .then(resolve("T")).expect(noDeposedCopy)
    .expect(w.flights == Set() and gh.acrossRestore == Set() and not(gh.deposedCopy))

  action retryDoesNotWriteTest_0 = init
    .then(ownerSuspend("S")).expect(retryAppliesOnce)
    .then(fanMark).expect(retryAppliesOnce)
    .then(fanCopy).expect(retryAppliesOnce)
    .then(fanRecord).expect(retryAppliesOnce)
    .then(fanAnswer).expect(retryAppliesOnce)
    .then(ownerRetry("S")).expect(retryAppliesOnce)
    .then(fanMark).expect(retryAppliesOnce)
    .then(maybeCopy).expect(retryAppliesOnce)
  run retryDoesNotWriteTest = retryDoesNotWriteTest_0
    .then(maybeRecord).expect(retryAppliesOnce)
    .expect(retryAppliesOnce)

  action conflictOfSameCreateReanswersTest_0 = init
    .then(ownerSuspend("S")).expect(conflictIsReread)
    .then(fanMark).expect(conflictIsReread)
    .then(fanCopy).expect(conflictIsReread)
    .then(takeover).expect(conflictIsReread)
    .then(fanMark).expect(conflictIsReread)
    .then(fanCopy).expect(conflictIsReread)
    .then(land("S")).expect(conflictIsReread)
    .then(fanRecord).expect(conflictIsReread)
  run conflictOfSameCreateReanswersTest = conflictOfSameCreateReanswersTest_0
    .then(fanMark).expect(conflictIsReread)
    .expect(w.lane.exists(a => a.s == "S" and a.res == "applied") and agree(rec("S"), cpy("S")) and conflictIsReread)
}
