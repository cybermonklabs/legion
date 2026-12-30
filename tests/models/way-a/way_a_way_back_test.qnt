// -*- mode: Bluespec; -*-
module way_a_way_back_test {
  import wayAWayBack.* from "./way_a_way_back"

  // X goes back: the tool's reading, the end, the count (the read service up or down) and the old side.
  action backWith(x: str, can: bool): bool = btoolRead(x).then(bend).then(bask(can)).then(boldAll)

  // First order: A has unread messages 4 and 5 and crashes; X takes it by the handover at 6 and goes back before it has
  // read them.
  action unreadThenHand: bool = binit.then(bmsg("A")).then(bmsg("A")).then(bhand("A", "X"))
  run unreadCountedCaseTest =
    unreadThenHand.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(4, 5))
  run unreadUncountedCaseTest = unreadThenHand.then(backWith("X", false)).expect(WayBackHolds and wb.word.coverAll)
  // X reads message 4 before it goes back: only 5 is left to count.
  run readBeforeCaseTest = unreadThenHand.then(bread("A")).then(backWith("X", true))
    .expect(WayBackHolds and wb.word.counted == Set(5) and wb.dlv == Set((4, "X")))
  // X replaced nobody and was never replaced: it passes at once, with no letter.
  run nobodyReplacedCaseTest = binit.then(bmsg("A")).then(backWith("X", false))
    .expect(WayBackHolds and wb.word.given and not(wb.word.coverAll) and wb.word.counted == Set())
  // Fault "no-word-uncounted": the read service gives no answer, and X hears nothing of 4 and 5.
  run noWordUncountedTest = unreadThenHand.then(backWith("X", false)).expect(WordCovers)
  // Fault "no-word": no letter at all.
  run noWordTest = unreadThenHand.then(backWith("X", true)).expect(WordCovers)

  // Second order: A leads to X from 4; X is busy, and messages 5 and 6 for A lie unread in X's mailbox; A is opened
  // again at 7; X goes back.
  action openedAgain: bool = binit.then(bhand("A", "X")).then(bmsg("A")).then(bmsg("A")).then(bsignin("A"))
  run openedCountedCaseTest = openedAgain.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(5, 6))
  run openedUncountedCaseTest = openedAgain.then(backWith("X", false)).expect(WayBackHolds and wb.word.coverAll)
  // Fault "uncounted-leads-only": without a count, the letter names only the sessions that lead to X now; A no longer
  // does.
  run uncountedLeadsOnlyTest = openedAgain.then(backWith("X", false)).expect(WordCovers)

  // First case: A leads to B (4), message 5 for A lands in B's mailbox, then B leads to X (6), and X goes back. The
  // copy lies in B's mailbox under A's name.
  action throughB: bool = binit.then(bhand("A", "B")).then(bmsg("A")).then(bhand("B", "X"))
  run throughBCaseTest = throughB.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(5))
  // Faults "count-own-mailbox" (A's mail looked for in A's mailbox only) and "count-own-name" (X's own mail alone).
  run countOwnMailboxTest = throughB.then(backWith("X", true)).expect(WordCovers)
  run countOwnNameTest = throughB.then(backWith("X", true)).expect(WordCovers)
  // Message 4 for A lies in A's own mailbox; then A leads to B (5) and B to X (6): X reads A's mailbox through the
  // older link A to B.
  action olderLink: bool = binit.then(bmsg("A")).then(bhand("A", "B")).then(bhand("B", "X"))
  run olderLinkCaseTest = olderLink.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(4))
  // Fault "count-direct-only": the count leaves out A's mailbox.
  run countDirectOnlyTest = olderLink.then(backWith("X", true)).expect(WordCovers)

  // After the end: A leads to X (4), X goes back (end at 5), and message 6 for A lies in A's own mailbox.
  action afterEnd: bool = binit.then(bhand("A", "X")).then(backWith("X", true)).then(bmsg("A"))
  run afterEndCaseTest = afterEnd.expect(WayBackHolds and AfterEndOwn and holders(6) == Set("A"))
  // Faults "after-end-to-h" and "after-end-nobody": message 6 goes into X's mailbox, or into none.
  run afterEndToHTest = afterEnd.expect(AfterEndOwn)
  run afterEndNobodyTest = afterEnd.expect(AfterEndOwn)
  // The chain A, B, X (handovers at 4 and 5), X goes back (end at 6): message 7 for A lies in A's own mailbox and 8 for
  // B in B's; A signs in again at 9 and finds 7.
  action chainAfterEnd: bool =
    binit.then(bhand("A", "B")).then(bhand("B", "X")).then(backWith("X", true)).then(bmsg("A")).then(bmsg("B"))
  run afterEndChainCaseTest = chainAfterEnd.then(bsignin("A"))
    .expect(WayBackHolds and holders(7) == Set("A") and holders(8) == Set("B") and unreadIn("A").contains(7))
  // B signs in instead of A, reads A's mailbox because A's entry leads to B, and gets 7.
  run bSignsInCaseTest = chainAfterEnd.then(bsignin("B")).then(bread("A")).then(bread("B"))
    .expect(WayBackHolds and wb.dlv == Set((7, "B"), (8, "B")))
  // Fault "link-before-dead": 7 lies in B's mailbox; A signs in at 9 and does not find it, and nobody reads B's mailbox.
  run linkBeforeDeadTest = chainAfterEnd.then(bsignin("A")).expect(AfterEndOwn)
  // The second dead end: B is replaced by X (4); A's handover to B (5) is written while B's list does not stand, so it
  // leads to B's older handover; message 6 for A lies in A's own mailbox. Then B starts and reads it, or A does.
  action olderDead: bool = binit.then(bhand("B", "X")).then(bhandNoList("A", "B")).then(bmsg("A"))
  run olderDeadBStartsCaseTest = olderDead.then(bsignin("B")).then(bread("A"))
    .expect(holders(6) == Set("A") and wb.dlv == Set((6, "B")))
  run olderDeadAStartsCaseTest = olderDead.then(bsignin("A")).then(bread("A"))
    .expect(holders(6) == Set("A") and wb.dlv == Set((6, "A")))

  // First order: A has read message 4; A leads to B (5); message 6 for A goes to B, which reads it; A signs in over the
  // handover (7); message 8 for A is unread when A goes back. The old side begins at 7, not at 5.
  action signinOrder: bool = binit.then(bmsg("A")).then(bread("A")).then(bhand("A", "B")).then(bmsg("A"))
    .then(bread("B")).then(bsignin("A")).then(bmsg("A")).then(backWith("A", true))
  run signinCaseTest =
    signinOrder.expect(WayBackHolds and wb.ostart == 7 and wb.dlv == Set((4, "A"), (6, "B"), (8, "A")))
  // Fault "old-from-receipt": the old side begins at 5 and serves 6 to A, which B had.
  run oldFromReceiptTest = signinOrder.expect(NoTwoAgents)

  // Second order: A leads to B (4); A goes back while the handover stands, with the read service down at first; message
  // 5 for A goes to B, which reads it; the end lands at 6; message 7 is the old side's.
  action standsOrder: bool = binit.then(bhand("A", "B")).then(btoolRead("A")).then(bask(false)).then(bmsg("A"))
    .then(bread("B")).then(boldAll).then(bend).then(bmsg("A")).then(boldAll)
  run handoverStandsCaseTest = standsOrder
    .expect(WayBackHolds and wb.dlv == Set((5, "B"), (7, "A")) and wb.word.wentTo == "B" and wb.word.since == 4)
  // Fault "old-before-end": the old side serves from 5 before the end stands, and A gets 5, which B had.
  run oldBeforeEndTest = standsOrder.expect(NoTwoAgents)
  // The same while B is back (5) at the reading and moves over again (6): message 7 for A goes to B again.
  action movedOverAgain: bool = binit.then(bhand("A", "B")).then(bbackOther("B")).then(btoolRead("A")).then(bask(false))
    .then(bsignin("B")).then(bmsg("A")).then(bread("B")).then(boldAll).then(bend).then(boldAll)
  run movedOverAgainCaseTest = movedOverAgain.expect(WayBackHolds and wb.dlv == Set((7, "B")))
  // Fault "wait-if-leads": the handover led nowhere at the reading, so the old side did not wait, and A gets 7 too.
  run waitIfLeadsTest = movedOverAgain.expect(NoTwoAgents)

  // Third order: A has unread messages 4 and 5 and crashes; B takes it at 6 and reads none; A goes back and its end
  // lands at 7 over the handover. Nobody reads A's mailbox after that: the count takes 4 and 5, and the letter says
  // that A's mail went to B since 6.
  action ownBeforeHandover: bool = binit.then(bmsg("A")).then(bmsg("A")).then(bhand("A", "B")).then(backWith("A", true))
  run ownBeforeHandoverCaseTest = ownBeforeHandover.expect(WayBackHolds and wb.word.counted == Set(4, 5)
    and wb.word.wentTo == "B" and wb.word.since == 6 and reader("A") == "")
  // Faults "own-before-signin" (A never signed in over the handover) and "no-went-to".
  run ownBeforeSigninTest = ownBeforeHandover.expect(WordCovers)
  run noWentToTest = ownBeforeHandover.expect(WordCovers)
  // X has unread message 4; B takes it over (5) and reads none; X signs in again (6) and goes back before reading 4.
  // The old side begins at 6, so the count takes 4.
  action ownBeforeSignin: bool = binit.then(bmsg("X")).then(bhand("X", "B")).then(bsignin("X")).then(backWith("X", true))
  run ownBeforeSigninCaseTest = ownBeforeSignin.expect(WayBackHolds and wb.ostart == 6 and wb.word.counted == Set(4))
  // Fault "count-others-only": 4 is left out.
  run countOthersOnlyTest = ownBeforeSignin.expect(WordCovers)

  // The count's own path: fan-out stops after the handover A to X (4), so message 5 for A is not yet copied when X goes
  // back (end at 6). The first answer is "not known yet"; once fan-out has passed the end the count takes 5; if it has
  // not by the last ask, the letter says "there may be".
  action lagAsk: bool =
    binit.then(bhand("A", "X")).then(bfanStop).then(bmsg("A")).then(btoolRead("X")).then(bend).then(bask(true))
  run countNotKnownCaseTest = lagAsk.then(bfanAll).then(bask(true)).then(boldAll)
    .expect(WayBackHolds and wb.asks == 2 and wb.word.counted == Set(5))
  run countStillNotKnownCaseTest = lagAsk.then(bask(true)).then(bask(true)).then(bask(true)).then(bask(true))
    .then(bask(true)).then(bask(true)).then(bfanAll).expect(WayBackHolds and wb.word.coverAll)
  // Fault "count-before-passed": the first count is taken as complete, and 5 lands after it.
  run countBeforePassedTest = lagAsk.then(bfanAll).expect(WordCovers)

  // The old side serves the mover's name alone: A leads to X (4), X goes back (end 5); message 6 for A lies in A's
  // mailbox; A signs in again (7) and reads it.
  action otherNames: bool = afterEnd.then(boldAll).then(bsignin("A")).then(bread("A"))
  run oldOwnNameCaseTest = otherNames.expect(WayBackHolds and wb.dlv == Set((6, "A")))
  // Fault "old-other-names": X gets 6 by the old side, and A from its mailbox.
  run oldOtherNamesTest = otherNames.expect(NoTwoAgents)
}
