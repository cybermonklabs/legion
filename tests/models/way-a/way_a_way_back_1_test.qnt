// -*- mode: Bluespec; -*-
module way_a_way_back_1_test {
  import wayAWayBack.* from "./way_a_way_back"
  import wayAWayBackRuns.* from "./way_a_way_back_runs"

  run unreadUncountedCaseTest = unreadThenHand.then(backWith("X", false)).expect(WayBackHolds and wb.word.coverAll)
  // Fault "no-word-uncounted": the read service gives no answer, and X hears nothing of 4 and 5.
  run noWordUncountedTest = unreadThenHand.then(backWith("X", false)).expect(WordCovers)
  run openedCountedCaseTest = openedAgain.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(5, 6))
  // Faults "count-own-mailbox" (A's mail looked for in A's mailbox only) and "count-own-name" (X's own mail alone).
  run countOwnMailboxTest = throughB.then(backWith("X", true)).expect(WordCovers)
  run olderLinkCaseTest = olderLink.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(4))
  // Faults "after-end-to-h" and "after-end-nobody": message 6 goes into X's mailbox, or into none.
  run afterEndToHTest = afterEnd.expect(AfterEndOwn)
  // B signs in instead of A, reads A's mailbox because A's entry leads to B, and gets 7.
  run bSignsInCaseTest = chainAfterEnd.then(bsignin("B")).then(bread("A")).then(bread("B"))
    .expect(WayBackHolds and wb.dlv == Set((7, "B"), (8, "B")))
  run signinCaseTest =
    signinOrder.expect(WayBackHolds and wb.ostart == 7 and wb.dlv == Set((4, "A"), (6, "B"), (8, "A")))
  // Fault "old-from-receipt": the old side begins at 5 and serves 6 to A, which B had.
  run oldFromReceiptTest = signinOrder.expect(NoTwoAgents)
  run ownBeforeHandoverCaseTest = ownBeforeHandover.expect(WayBackHolds and wb.word.counted == Set(4, 5)
    and wb.word.wentTo == "B" and wb.word.since == 6 and reader("A") == "")
  // Faults "own-before-signin" (A never signed in over the handover) and "no-went-to".
  run ownBeforeSigninTest = ownBeforeHandover.expect(WordCovers)
  run countStillNotKnownCaseTest = lagAsk.then(bask(true)).then(bask(true)).then(bask(true)).then(bask(true))
    .then(bask(true)).then(bask(true)).then(bfanAll).expect(WayBackHolds and wb.word.coverAll)
  // Fault "count-before-passed": the first count is taken as complete, and 5 lands after it.
  run countBeforePassedTest = lagAsk.then(bfanAll).expect(WordCovers)
}
