// -*- mode: Bluespec; -*-
module way_a_moves_1_test {
  import wayAMoves.* from "./way_a_moves"
  import wayAMovesRuns.* from "./way_a_moves_runs"

  run thereBackAgainCaseTest = thereBackAgain.expect(VAllShown and VOrder and v.shown == [1, 2, 4, 5, 6, 8, 10])
  run lateAfterMoveCaseTest = lateAfterMove.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5])
  run backOwedCaseTest = backOwed.expect(VAllShown and VOrder and v.shown == [2, 3, 4])
  run markAtBackCaseTest =
    markAtBack.expect(v.fan.behind).then(vsliceStep).then(vsliceStep).then(vsliceStep)
      .then(vdrainOld).expect(not(v.fan.behind) and VAllShown and VOrder)
  run quickBackCaseTest = quickBack.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5, 6])
  run endedBeforeRowCaseTest = endedBeforeRow.expect(movedChecks and v.fan.lst.num == 3 and hasCopy(2) and not(hasCopy(4)))
  run placeBeforeListRowTest = endedBeforeRow.expect(MovedNoUnaskedCopy)
  run stopNoteCopyCaseTest = stopNoteCopy.expect(movedChecks and allCopied(Set(1, 2, 3, 4)))
  run bucketAfterCopiesCaseTest =
    bucketAfterCopies.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and v.mbox.length() == 4 and
      v.told.exists(g => g.why == "bucket"))
  // Fault "newest-copy-decides": the newest copy names the move, so the next owner takes the start place as taken and
  // goes on from the list: 4 is never copied, though the log holds it (the gap is told).
  run newestCopyDecidesTest = bucketAfterCopies.expect(MovedStandingCopied)
  run gapStopCaseTest = gapStop.expect(movedChecks and hasCopy(2) and ent(3).from == 0 and toldFor(1))
  // Fault "word-next-write": the noted gap's write took the word out, so the third try counts as away long: 2 is
  // never copied.
  run wordNextWriteTest = gapStop.expect(MovedStandingCopied)
  run away120CaseTest =
    away120.expect(movedChecks and hasCopy(3) and not(hasCopy(4)) and not(hasCopy(5)) and ent(6).from == -1 and
      ent(6).tps == Set("A") and v.told.exists(g => g.why == "away" and g.lo < 5 and 5 <= g.hi) and v.shown == [3])
  // Fault "word-any-identity": the word counts, the session counts as away long, and 1 to 3 are never copied.
  run wordAnyIdentityTest = restoreFirst.expect(MovedStandingCopied)
  run restoreBeforeMoveCaseTest = restoreBeforeMove.expect(movedChecks and hasCopy(2) and ent(3).from == 3)
  // Fault "from-number-raw": fan-out begins at `from`'s number (3) under the new identity, past the new message.
  run fromNumberRawTest = restoreBeforeMove.expect(MovedStandingCopied)
  run followLaterCaseTest = followLater.expect(movedChecks and not(hasCopy(1)) and not(hasCopy(3)) and hasCopy(5))
  // Fault "row-lacks-note": the second list makes fan-out take the start place again, by the list that names B, and
  // 1 and 3 are copied: mail from before the follow.
  run rowLacksNoteTest = followLater.expect(NoEarlyFollowMail)
}
