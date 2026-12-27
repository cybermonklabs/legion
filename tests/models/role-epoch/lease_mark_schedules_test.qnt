module lease_mark_schedules_test {
  import lease_mark_schedules.* from "./lease_mark_schedules"
  import lease_marks.* from "./lease_marks"
  import lease_mark_log.* from "./lease_mark_log"
  import lease_log.* from "./lease_log"
  import role_epoch_lease_steps.* from "./role_epoch_lease"

  run markedHolderClaimAndReapTest = initMarkCase("suspend", 0)
    .then(applySuspend(1, 1, Set("a")))
    .then(markClaim("s2", "p1", "soft", 0)).expect(suspendMarkClaims and lease.holder == "s1")
    .then(markReap(0)).expect(suspendMarkClaims and lease.holder == "s1")
    .then(markClaim("s2", "p1", "hard", 0)).expect(suspendMarkClaims and lease.holder == "s2")
  run endedMarkRestoresOrdinaryClaimTest = initMarkCase("suspend", 3)
    .then(applySuspend(1, 1, Set("a"))).then(endSuspend(1, 1))
    .then(markClaim("s2", "p1", "soft", 0)).expect(suspendMarkClaims and lease.holder == "s2")
  run twoMarksAndSameNRewriteTest = initMarkCase("suspend", 3)
    .then(markAdmit("a")).then(markCopy(1)).then(markIndex(1)).then(markStored(1, 0))
    .then(markAdmit("b")).then(markCopy(2)).then(markIndex(2)).then(markStored(2, 0))
    .then(applySuspend(1, 1, Set("a"))).then(learnMark(0)).expect(suspendMarkWakes and marks.wakes.size() == 1)
    .then(endSuspend(1, 1)).then(applySuspend(1, 2, Set("b"))).then(learnMark(0))
    .expect(suspendMarkWakes and marks.wakes.size() == 2)
    .then(rewriteSuspend).then(learnMark(0)).expect(suspendMarkWakes and marks.wakes.size() == 2)
  run indexThenCompareAndSetWakesTest = initMarkCase("markread", 4)
    .then(markAdmit("a")).then(markCopy(1)).then(applySuspend(1, 1, Set("a")))
    .then(noneWaits(0)).expect(P0)
    .then(markIndex(1)).then(markStored(1, 0)).expect(P1a and marks.wakes.size() == 1)
  run fullBucketRefusesEveryFreshDecisionTest = initMarkCase("markread", 15)
    .then(readSuspend(0, "cached")).then(markFull(true))
    .then(markClaim("s2", "p1", "soft", 0)).expect(P4 and lease.holder == "s1")
    .then(endMarkUnreadability).then(retrySoftClaim(0)).expect(P4 and lease.holder == "s2")
}
