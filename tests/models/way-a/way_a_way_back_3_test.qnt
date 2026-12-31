// -*- mode: Bluespec; -*-
module way_a_way_back_3_test {
  import wayAWayBack.* from "./way_a_way_back"
  import wayAWayBackRuns.* from "./way_a_way_back_runs"

  run unreadCountedCaseTest =
    unreadThenHand.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(4, 5))
  // X replaced nobody and was never replaced: it passes at once, with no letter.
  run nobodyReplacedCaseTest = binit.then(bmsg("A")).then(backWith("X", false))
    .expect(WayBackHolds and wb.word.given and not(wb.word.coverAll) and wb.word.counted == Set())
  // Fault "uncounted-leads-only": without a count, the letter names only the sessions that lead to X now; A no longer
  // does.
  run uncountedLeadsOnlyTest = openedAgain.then(backWith("X", false)).expect(WordCovers)
  run throughBCaseTest = throughB.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(5))
  // Fault "count-direct-only": the count leaves out A's mailbox.
  run countDirectOnlyTest = olderLink.then(backWith("X", true)).expect(WordCovers)
  run afterEndChainCaseTest = chainAfterEnd.then(bsignin("A"))
    .expect(WayBackHolds and holders(7) == Set("A") and holders(8) == Set("B") and unreadIn("A").contains(7))
  // Fault "link-before-dead": 7 lies in B's mailbox; A signs in at 9 and does not find it, and nobody reads B's mailbox.
  run linkBeforeDeadTest = chainAfterEnd.then(bsignin("A")).expect(AfterEndOwn)
  run olderDeadAStartsCaseTest = olderDead.then(bsignin("A")).then(bread("A"))
    .expect(holders(6) == Set("A") and wb.dlv == Set((6, "A")))
  run movedOverAgainCaseTest = movedOverAgain.expect(WayBackHolds and wb.dlv == Set((7, "B")))
  // Fault "wait-if-leads": the handover led nowhere at the reading, so the old side did not wait, and A gets 7 too.
  run waitIfLeadsTest = movedOverAgain.expect(NoTwoAgents)
  // Fault "count-others-only": 4 is left out.
  run countOthersOnlyTest = ownBeforeSignin.expect(WordCovers)
  run countNotKnownCaseTest = lagAsk.then(bfanAll).then(bask(true)).then(boldAll)
    .expect(WayBackHolds and wb.asks == 2 and wb.word.counted == Set(5))
}
