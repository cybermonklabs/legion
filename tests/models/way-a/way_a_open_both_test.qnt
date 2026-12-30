// -*- mode: Bluespec; -*-
module way_a_open_both_test {
  import wayAOpenBoth.* from "./way_a_open_both"

  action oread(r: str, p: int): bool = ofetch(r, p).then(ogive(r, p)).then(orcpt(r, p))
  action chain: bool = oinitWith(false)
  // The after-end order: C goes back (6); message 7 for A lies in A's mailbox.
  action afterEnd: bool = chain.then(oback("C")).then(omsg("A")).then(ofan).then(ofan)
  // A first: A reads 7 from its own mailbox; B, opened after, has nothing of it.
  run aFirstCaseTest = afterEnd.then(osignin("A")).then(oread("A", 7)).then(osignin("B"))
    .expect(OpenBothCheck and NamedSessionRule and o.copies.get(7).box == "A" and o.dlv == Set((7, "A", "turn"))
      and not(canRead(o, "B", 7)))
  // B first: A's chain ends at B, which reads A's mailbox and confirms 7; A, opened after, sees it as a card.
  run bFirstCaseTest = afterEnd.then(osignin("B")).then(oread("B", 7)).then(osignin("A")).then(ofetch("A", 7))
    .expect(OpenBothCheck and o.dlv == Set((7, "B", "turn"), (7, "A", "card")))
  // Both at the same time: B's host has 7 open when A signs in; B's receipt moves no number, and A acts on 7 too.
  run bothCaseTest = afterEnd.then(osignin("B")).then(ofetch("B", 7)).then(ogive("B", 7)).then(osignin("A"))
    .then(orcpt("B", 7)).then(oread("A", 7))
    .expect(OpenBothCheck and not(noBoth) and o.openAtChange == Set((7, "B")) and o.conf == Set(7))
  // B's library holds 7 but has not given it when A signs in: it drops it, and A acts on 7.
  run libraryDropCaseTest = afterEnd.then(osignin("B")).then(ofetch("B", 7)).then(osignin("A")).then(odrop("B", 7))
    .then(oread("A", 7)).expect(OpenBothCheck and o.dlv == Set((7, "A", "turn")))
  // C moves over again: it had finished A's and B's mailboxes before it went back (6); messages 7 for A and 8 for B
  // lie in their mailboxes; C's sign-in (9) makes both unfinished, and C reads them.
  action overAgain: bool = chain.then(ofinish("C", "A")).then(ofinish("C", "B")).then(oback("C")).then(omsg("A"))
    .then(omsg("B")).then(ofan).then(ofan).then(ofan).then(osignin("C"))
  run overAgainCaseTest = overAgain.then(oread("C", 7)).then(oread("C", 8))
    .expect(OpenBothCheck and not(noOverAgain) and o.dlv == Set((7, "C", "turn"), (8, "C", "turn")))
  // Fault "finished-kept": after C's sign-in A's mailbox still counts as finished, and 7 is left.
  run finishedKeptTest = overAgain.expect(NoStranded)
  // C finished A's mailbox; B is opened again (6) and goes back (7); message 8 for A lies in A's mailbox; B moves over
  // again (9) and ends before reading it; C takes B back (10), and C reads 8.
  action linkAgain: bool = chain.then(ofinish("C", "A")).then(osignin("B")).then(oback("B")).then(omsg("A")).then(ofan)
    .then(ofan).then(ofan).then(osignin("B")).then(oend("B")).then(otake("C", "B"))
  run linkAgainCaseTest = linkAgain.then(oread("C", 8))
    .expect(OpenBothCheck and not(noLinkAgain) and o.copies.get(8).box == "A" and o.dlv == Set((8, "C", "turn")))
  // Fault "later-link-ignored": the later link B to C does not count, A's mailbox stays finished for C, and 8 is left.
  run laterLinkIgnoredTest = linkAgain.expect(NoStranded)
  // The second dead end: message 6 for A lies in A's mailbox; then B starts and reads it, or A does.
  action olderMsg: bool = oinitWith(true).then(omsg("A")).then(ofan)
  run olderBStartsCaseTest = olderMsg.then(osignin("B")).then(oread("B", 6))
    .expect(OpenBothCheck and o.copies.get(6) == { name: "A", box: "A", dead: true } and not(noOlderB))
  run olderAStartsCaseTest = olderMsg.then(osignin("A")).then(oread("A", 6)).expect(OpenBothCheck and not(noOlderA))
  // Fault "link-before-dead": 7 lies in B's mailbox; A signs in and cannot get it, and nobody reads B's mailbox.
  run linkBeforeDeadTest = afterEnd.then(osignin("A")).expect(NamedSessionRule)
  // Fault "handover-only": A stops at its handover (4) and does not get 7.
  run handoverOnlyTest = afterEnd.then(osignin("A")).expect(not(NoStranded))

  // Way (c): B's takeover of A has read A's list and noted A in B's record when B dies; C takes B (B to C at 4); then
  // B's takeover writes A to B (5), since A's list is still A's last entry. A's handover leads to B's older handover.
  // Message 6 for A lies in A's mailbox, and C, which holds A by its record, runs without it.
  action wayCInflight: bool = oinitWay("wayC").then(tStart("B", "A")).then(tNote("B", "A")).then(oend("B"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tWrite("B", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan)
  run wayCInflightFindingTest = wayCInflight.expect(not(noOlderTarget) and not(noOrphan) and OpenBothCheck
    and NamedSessionRule and o.copies.get(6) == { name: "A", box: "A", dead: true } and o.rec.names.get("C") == Set("B", "A"))
  // Then B starts and reads 6, or A does.
  run wayCBStartsCaseTest = wayCInflight.then(osignin("B")).then(oread("B", 6))
    .expect(OpenBothCheck and o.dlv == Set((6, "B", "turn")))
  run wayCAStartsCaseTest = wayCInflight.then(osignin("A")).then(oread("A", 6))
    .expect(OpenBothCheck and o.dlv == Set((6, "A", "turn")))
  // Where C closes B's record before B's takeover notes A, the note is refused and no handover of A is written.
  run wayCClosedCaseTest = oinitWay("wayC").then(tStart("B", "A")).then(oend("B")).then(tStart("C", "B"))
    .then(tNote("B", "A").fail())
  // With the replicas' retries: B's takeover of A stops after the note, and its look stays open; C takes B (4); a
  // replica goes through B's look again and writes A to B (5), which leads to B's older handover.
  run wayRetryFindingTest = oinitWay("wayRetry").then(tStart("B", "A")).then(tNote("B", "A")).then(tStop("B", "A"))
    .then(oend("B")).then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tRetry("B", "A"))
    .then(tNote("B", "A")).then(tWrite("B", "A")).expect(not(noOlderTarget))
  // A renewal of A's handover (4) after B was replaced by C (5) keeps the number 4, so A's chain still leads to C.
  action renewA: bool = oinitWay("wayRenew").then(otake("B", "A")).then(oend("B")).then(otake("C", "B"))
    .then(renRead("A")).then(renWrite("A"))
  run wayRenewCaseTest = renewA.expect(noOlderTarget and walk(o, "A", o.last + 1).end == "C")
  // Fault "renewal-new-number": the renewal at 6 takes the number 6, and B's handover (5) is older than it.
  run renewalNewNumberTest = renewA.expect(noOlderTarget)
}
