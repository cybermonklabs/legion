// -*- mode: Bluespec; -*-
module way_a_moves_2_test {
  import wayAMoves.* from "./way_a_moves"
  import wayAMovesRuns.* from "./way_a_moves_runs"

  run lateAfterMoveCaseTest = lateAfterMove.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5])
  run endBehindCaseTest =
    endBehind.expect(VAllShown and VOrder and not(copyPastEnd) and v.mbox.length() == 3 and v.shown == [2, 3, 4, 6])
  run quickBackCaseTest = quickBack.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5, 6])
  run stopMarkNoteCaseTest = stopFirstStep.expect(movedChecks and allCopied(Set(1, 2, 3, 4)))
  // Fault "note-first": the first step was the note. The next owner takes the start place as taken, finds no mark,
  // and goes on from the list: 1 to 4 are never copied, and nobody is told.
  run noteFirstTest = stopFirstStep.expect(MovedStandingCopied)
  run bucketAfterCopiesCaseTest =
    bucketAfterCopies.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and v.mbox.length() == 4 and
      v.told.exists(g => g.why == "bucket"))
  // Fault "no-line-two": the record names the move, so the session counts as away long: no `from`, a gap, and 1 to 4,
  // which the log holds, are never copied.
  run noLineTwoTest = recordStop.expect(MovedStandingCopied)
  run sleeperCaseTest =
    sleeper.expect(movedChecks and ent(4).from == 0 and allCopied(Set(2, 3)) and toldFor(1) and v.shown == [2, 3])
  // Fault "word-any-identity": the word counts, the session counts as away long, and 1 to 3 are never copied.
  run wordAnyIdentityTest = restoreFirst.expect(MovedStandingCopied)
  run restoreBeforeMoveCaseTest = restoreBeforeMove.expect(movedChecks and hasCopy(2) and ent(3).from == 3)
  run restoreBeginsAgainCaseTest = restoreStay.then(vfanAll)
    .expect(movedChecks and allCopied(Set(1, 2)) and v.told.exists(g => g.why == "restore" and g.lo == 2))
  run lineThreeAfterRestoreCaseTest = lineThree
    .expect(movedChecks and hasCopy(1) and not(hasCopy(2)) and toldFor(2) and ent(3).from == -1 and ent(3).r3)
  // Fault "old-log-copy-counts": copy 2 of the earlier identity counts, and fan-out passes message 1 with no copy.
  run oldLogCopyCountsTest = restoredMoreTopics.then(vbackStep).expect(MovedStandingCopied)
  run renewedBehindCaseTest = renewedBehind.expect(movedChecks and allCopied(Set(1, 2, 3)) and ent(5).from == 0)
  run followBetweenMarkNoteCaseTest =
    followBetweenMarkNote.expect(NoEarlyFollowMail and MovedStandingCopied and MovedNoSilentLoss
      and not(hasCopy(1)) and hasCopy(2))
  // Fault "takeover-by-newest-list": the mark takes list 4 at once, and 2, from before the follow, is copied.
  run takeoverByNewestListTest = followAged.expect(NoEarlyFollowMail)
}
