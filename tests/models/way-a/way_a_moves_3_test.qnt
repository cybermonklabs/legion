// -*- mode: Bluespec; -*-
module way_a_moves_3_test {
  import wayAMoves.* from "./way_a_moves"
  import wayAMovesRuns.* from "./way_a_moves_runs"

  run thereBackAgainCaseTest = thereBackAgain.expect(VAllShown and VOrder and v.shown == [1, 2, 4, 5, 6, 8, 10])
  run lateNotBehindCaseTest = lateNotBehind.expect(VAllShown and VOrder and not(v.fan.behind))
  run markAtBackCaseTest =
    markAtBack.expect(v.fan.behind).then(vsliceStep).then(vsliceStep).then(vsliceStep)
      .then(vdrainOld).expect(not(v.fan.behind) and VAllShown and VOrder)
  run ownerBackCaseTest = ownerBack.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5, 6])
  run stopMarkNoteCaseTest = stopFirstStep.expect(movedChecks and allCopied(Set(1, 2, 3, 4)))
  run bucketAfterCopiesCaseTest =
    bucketAfterCopies.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and v.mbox.length() == 4 and
      v.told.exists(g => g.why == "bucket"))
  // Fault "newest-copy-decides": the newest copy names the move, so the next owner takes the start place as taken and
  // goes on from the list: 4 is never copied, though the log holds it (the gap is told).
  run newestCopyDecidesTest = bucketAfterCopies.expect(MovedStandingCopied)
  // Fault "word-next-write": the noted gap's write took the word out, so the third try counts as away long: 2 is
  // never copied.
  run wordNextWriteTest = gapStop.expect(MovedStandingCopied)
  run sleeperCaseTest =
    sleeper.expect(movedChecks and ent(4).from == 0 and allCopied(Set(2, 3)) and toldFor(1) and v.shown == [2, 3])
  run restoreBeforeMoveCaseTest = restoreBeforeMove.expect(movedChecks and hasCopy(2) and ent(3).from == 3)
  // Fault "start-from-record": the record of moves came back from before the move and names none, so fan-out takes no
  // start place and the new message is never copied.
  run startFromRecordTest = restoreBeforeMove.expect(MovedStandingCopied)
  run restoreBeginsAgainCaseTest = restoreStay.then(vfanAll)
    .expect(movedChecks and allCopied(Set(1, 2)) and v.told.exists(g => g.why == "restore" and g.lo == 2))
  run lineThreeAfterRestoreCaseTest = lineThree
    .expect(movedChecks and hasCopy(1) and not(hasCopy(2)) and toldFor(2) and ent(3).from == -1 and ent(3).r3)
  run renewedBehindCaseTest = renewedBehind.expect(movedChecks and allCopied(Set(1, 2, 3)) and ent(5).from == 0)
  // Fault "later-list-no-from": the second list has no `from`; fan-out begins at its place, and 2 is never copied,
  // with nobody told.
  run laterListNoFromTest = renewedAged.expect(MovedStandingCopied)
  run followBetweenMarkNoteCaseTest =
    followBetweenMarkNote.expect(NoEarlyFollowMail and MovedStandingCopied and MovedNoSilentLoss
      and not(hasCopy(1)) and hasCopy(2))
}
