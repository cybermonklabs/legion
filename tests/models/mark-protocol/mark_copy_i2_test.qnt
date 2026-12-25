module mark_copy_i2_test {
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

  run refusedRetryAnsweredRefusedTest = init
    .then(ownerSuspend("S")).expect(endedIsTrue)
    .then(fills).expect(endedIsTrue)
    .then(fanMark).expect(endedIsTrue)
    .then(fanCopy).expect(endedIsTrue)
    .then(fanRecord).expect(endedIsTrue)
    .then(fanWriteBack).expect(endedIsTrue)
    .then(ownerRetry("S")).expect(endedIsTrue)
    .then(fanMark).expect(endedIsTrue)
    .expect(cpy("S").key == "none" and w.fo.work.op == "create")

  action otherBindingReturnTest_0 = init
    .then(rsClaims("S")).expect(claimsKeptWhileStanding)
    .then(ownerSuspend("S")).expect(claimsKeptWhileStanding)
    .then(fanMark).expect(claimsKeptWhileStanding)
    .then(fanCopy).expect(claimsKeptWhileStanding)
    .then(fanRecord).expect(claimsKeptWhileStanding)
    .then(fanAnswer).expect(claimsKeptWhileStanding)
    .then(hear("S")).expect(claimsKeptWhileStanding)
    .then(ownerEnd("S")).expect(claimsKeptWhileStanding)
  action otherBindingReturnTest_1 = otherBindingReturnTest_0
    .then(fanEnd("S", "own")).expect(claimsKeptWhileStanding)
    .then(fanCopy).expect(claimsKeptWhileStanding)
    .then(fanRecord).expect(claimsKeptWhileStanding)
    .then(fanAnswer).expect(claimsKeptWhileStanding)
    .then(hear("S")).expect(claimsKeptWhileStanding)
    .then(rsDecides("S")).expect(claimsKeptWhileStanding)
    .then(headRetires("S")).expect(claimsKeptWhileStanding)
    .then(sessionReturns("S")).expect(claimsKeptWhileStanding)
  action otherBindingReturnTest_2 = otherBindingReturnTest_1
    .then(rsClaims("S")).expect(claimsKeptWhileStanding)
    .then(ownerSuspend("S")).expect(claimsKeptWhileStanding)
    .then(fanMark).expect(claimsKeptWhileStanding)
    .then(fanCopy).expect(claimsKeptWhileStanding)
    .then(fanRecord).expect(claimsKeptWhileStanding)
    .then(fanAnswer).expect(claimsKeptWhileStanding)
    .then(hear("S")).expect(claimsKeptWhileStanding)
    .then(rsDecides("S")).expect(claimsKeptWhileStanding)
  action otherBindingReturnTest_3 = otherBindingReturnTest_2
    .then(ownerEnd("S")).expect(claimsKeptWhileStanding)
    .then(fanEnd("S", "own")).expect(claimsKeptWhileStanding)
    .then(fanCopy).expect(claimsKeptWhileStanding)
    .then(fanRecord).expect(claimsKeptWhileStanding)
    .then(fanAnswer).expect(claimsKeptWhileStanding)
    .then(hear("S")).expect(claimsKeptWhileStanding)
    .then(rsDecides("S")).expect(claimsKeptWhileStanding)
    .then(tick).expect(claimsKeptWhileStanding)
  run otherBindingReturnTest = otherBindingReturnTest_3
    .then(tick).expect(claimsKeptWhileStanding)
    .then(tick).expect(claimsKeptWhileStanding)
    .then(tick).expect(claimsKeptWhileStanding)
    .then(fanEndKeyGoes("S", "own")).expect(claimsKeptWhileStanding)
    .then(fanDelete("S")).expect(claimsKeptWhileStanding)
    .then(fanCopy).expect(claimsKeptWhileStanding)
    .then(fanRecord).expect(claimsKeptWhileStanding)
    .expect(not(w.rs.claims.get("S").has) and not(rec("S").has) and cpy("S").g == 2 and gh.paths.contains("otherBindingReleased"))

  action replayedEndKeepsNewBindingTest_0 = init
    .then(ownerSuspend("S")).expect(endReplayIsIdempotent)
    .then(fanMark).expect(endReplayIsIdempotent)
    .then(fanCopy).expect(endReplayIsIdempotent)
    .then(fanRecord).expect(endReplayIsIdempotent)
    .then(fanAnswer).expect(endReplayIsIdempotent)
    .then(hear("S")).expect(endReplayIsIdempotent)
    .then(ownerDeletes("S")).expect(endReplayIsIdempotent)
    .then(fanEnd("S", "own")).expect(endReplayIsIdempotent)
  action replayedEndKeepsNewBindingTest_1 = replayedEndKeepsNewBindingTest_0
    .then(fanCopy).expect(endReplayIsIdempotent)
    .then(fanRecord).expect(endReplayIsIdempotent)
    .then(fanAnswer).expect(endReplayIsIdempotent)
    .then(hear("S")).expect(endReplayIsIdempotent)
    .then(sessionReturns("S")).expect(endReplayIsIdempotent)
    .then(ownerSuspend("S")).expect(endReplayIsIdempotent)
    .then(fanMark).expect(endReplayIsIdempotent)
    .then(fanCopy).expect(endReplayIsIdempotent)
  run replayedEndKeepsNewBindingTest = replayedEndKeepsNewBindingTest_1
    .then(fanRecord).expect(endReplayIsIdempotent)
    .then(fanAnswer).expect(endReplayIsIdempotent)
    .then(hear("S")).expect(endReplayIsIdempotent)
    .then(replayB("S")).expect(endReplayIsIdempotent)
    .expect(endReplayIsIdempotent)

  action replayDoesNotRewriteTest_0 = init
    .then(ownerSuspend("S")).expect(endReplayIsIdempotent)
    .then(fanMark).expect(endReplayIsIdempotent)
    .then(fanCopy).expect(endReplayIsIdempotent)
    .then(fanRecord).expect(endReplayIsIdempotent)
    .then(fanAnswer).expect(endReplayIsIdempotent)
    .then(hear("S")).expect(endReplayIsIdempotent)
    .then(ownerDeletes("S")).expect(endReplayIsIdempotent)
    .then(fanEnd("S", "own")).expect(endReplayIsIdempotent)
  action replayDoesNotRewriteTest_1 = replayDoesNotRewriteTest_0
    .then(fanCopy).expect(endReplayIsIdempotent)
    .then(fanRecord).expect(endReplayIsIdempotent)
    .then(fanAnswer).expect(endReplayIsIdempotent)
    .then(hear("S")).expect(endReplayIsIdempotent)
    .then(sessionReturns("S")).expect(endReplayIsIdempotent)
    .then(ownerSuspend("S")).expect(endReplayIsIdempotent)
    .then(fanMark).expect(endReplayIsIdempotent)
    .then(fanCopy).expect(endReplayIsIdempotent)
  run replayDoesNotRewriteTest = replayDoesNotRewriteTest_1
    .then(fanRecord).expect(endReplayIsIdempotent)
    .then(fanAnswer).expect(endReplayIsIdempotent)
    .then(hear("S")).expect(endReplayIsIdempotent)
    .then(replayB("S")).expect(endReplayIsIdempotent)
    .expect(endReplayIsIdempotent)
}
