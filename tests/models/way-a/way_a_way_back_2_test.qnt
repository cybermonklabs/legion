// -*- mode: Bluespec; -*-
module way_a_way_back_2_test {
  import wayAWayBack.* from "./way_a_way_back"
  import wayAWayBackRuns.* from "./way_a_way_back_runs"

  // X reads message 4 before it goes back: only 5 is left to count.
  run readBeforeCaseTest = unreadThenHand.then(bread("A")).then(backWith("X", true))
    .expect(WayBackHolds and wb.word.counted == Set(5) and wb.dlv == Set((4, "X")))
  // Fault "no-word": no letter at all.
  run noWordTest = unreadThenHand.then(backWith("X", true)).expect(WordCovers)
  run openedUncountedCaseTest = openedAgain.then(backWith("X", false)).expect(WayBackHolds and wb.word.coverAll)
  run countOwnNameTest = throughB.then(backWith("X", true)).expect(WordCovers)
  run afterEndCaseTest = afterEnd.expect(WayBackHolds and AfterEndOwn and holders(6) == Set("A"))
  run afterEndNobodyTest = afterEnd.expect(AfterEndOwn)
  run olderDeadBStartsCaseTest = olderDead.then(bsignin("B")).then(bread("A"))
    .expect(holders(6) == Set("A") and wb.dlv == Set((6, "B")))
  run handoverStandsCaseTest = standsOrder
    .expect(WayBackHolds and wb.dlv == Set((5, "B"), (7, "A")) and wb.word.wentTo == "B" and wb.word.since == 4)
  // Fault "old-before-end": the old side serves from 5 before the end stands, and A gets 5, which B had.
  run oldBeforeEndTest = standsOrder.expect(NoTwoAgents)
  run noWentToTest = ownBeforeHandover.expect(WordCovers)
  run ownBeforeSigninCaseTest = ownBeforeSignin.expect(WayBackHolds and wb.ostart == 6 and wb.word.counted == Set(4))
  run oldOwnNameCaseTest = otherNames.expect(WayBackHolds and wb.dlv == Set((6, "A")))
  // Fault "old-other-names": X gets 6 by the old side, and A from its mailbox.
  run oldOtherNamesTest = otherNames.expect(NoTwoAgents)
}
