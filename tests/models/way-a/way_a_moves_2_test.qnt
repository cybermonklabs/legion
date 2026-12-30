// -*- mode: Bluespec; -*-
module way_a_moves_2_test {
  import wayAMoves.* from "./way_a_moves"
  import wayAMovesRuns.* from "./way_a_moves_runs"

  run readOrderCaseTest = readOrder.expect(VAllShown and VOrder)
  run lateNotBehindCaseTest = lateNotBehind.expect(VAllShown and VOrder and not(v.fan.behind))
  run endBehindCaseTest =
    endBehind.expect(VAllShown and VOrder and not(copyPastEnd) and v.mbox.length() == 3 and v.shown == [2, 3, 4, 6])
  run overBackOverCaseTest = overBackOver.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5])
  run ownerBackCaseTest = ownerBack.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5, 6])
  run stopMarkNoteCaseTest = stopFirstStep.expect(movedChecks and allCopied(Set(1, 2, 3, 4)))
  // Fault "note-first": the first step was the note. The next owner takes the start place as taken, finds no mark,
  // and goes on from the list: 1 to 4 are never copied, and nobody is told.
  run noteFirstTest = stopFirstStep.expect(MovedStandingCopied)
  run stopAfterCopyCaseTest = stopAfterCopy.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and v.mbox.length() == 4)
  run recordStopCaseTest = recordStop.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and ent(5).from == 0)
  // Fault "no-line-two": the record names the move, so the session counts as away long: no `from`, a gap, and 1 to 4,
  // which the log holds, are never copied.
  run noLineTwoTest = recordStop.expect(MovedStandingCopied)
  run sleeperCaseTest =
    sleeper.expect(movedChecks and ent(4).from == 0 and allCopied(Set(2, 3)) and toldFor(1) and v.shown == [2, 3])
  // Fault "old-topics-always": the list at the sign-in adds the old side's topics though the word names the move, and
  // B comes back.
  run oldTopicsAlwaysTest = away120.expect(TopicStaysEnded)
  run restoreFirstCaseTest =
    restoreFirst.expect(movedChecks and allCopied(Set(1, 2, 3)) and ent(4).from == 0 and ent(4).flid == 1 and v.lid == 2)
  // Fault "start-from-record": the record of moves came back from before the move and names none, so fan-out takes no
  // start place and the new message is never copied.
  run startFromRecordTest = restoreBeforeMove.expect(MovedStandingCopied)
  run renewedBehindCaseTest = renewedBehind.expect(movedChecks and allCopied(Set(1, 2, 3)) and ent(5).from == 0)
  // Fault "later-list-no-from": the second list has no `from`; fan-out begins at its place, and 1 to 3 are never
  // copied, with nobody told.
  run laterListNoFromTest = renewedBehind.expect(MovedStandingCopied)
  run followBetweenMarkNoteCaseTest =
    followBetweenMarkNote.expect(NoEarlyFollowMail and MovedStandingCopied and MovedNoSilentLoss
      and not(hasCopy(1)) and hasCopy(2))
  run takeoverByNewestListTest = followBetweenMarkNote.expect(NoEarlyFollowMail)
}
