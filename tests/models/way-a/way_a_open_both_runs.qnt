// -*- mode: Bluespec; -*-
module wayAOpenBothRuns {
  import wayAOpenBoth.* from "./way_a_open_both"

  action oread(r: str, p: int): bool = ofetch(r, p).then(ogive(r, p)).then(orcpt(r, p))
  action chain: bool = oinitWith(false)
  // The after-end order: C goes back (6); message 7 for A lies in A's mailbox.
  action afterEnd: bool = chain.then(oback("C")).then(omsg("A")).then(ofan).then(ofan)
  // C moves over again: it had finished A's and B's mailboxes before it went back (6); messages 7 for A and 8 for B
  // lie in their mailboxes; C's sign-in (9) makes both unfinished, and C reads them.
  action overAgain: bool = chain.then(ofinish("C", "A")).then(ofinish("C", "B")).then(oback("C")).then(omsg("A"))
    .then(omsg("B")).then(ofan).then(ofan).then(ofan).then(osignin("C"))
  // C finished A's mailbox; B is opened again (6) and goes back (7); message 8 for A lies in A's mailbox; B moves over
  // again (9) and ends before reading it; C takes B back (10), and C reads 8.
  action linkAgain: bool = chain.then(ofinish("C", "A")).then(osignin("B")).then(oback("B")).then(omsg("A")).then(ofan)
    .then(ofan).then(ofan).then(osignin("B")).then(oend("B")).then(otake("C", "B"))
  // The second dead end: message 6 for A lies in A's mailbox; then B starts and reads it, or A does.
  action olderMsg: bool = oinitWith(true).then(omsg("A")).then(ofan)
  // Point 10 with a page on its way (the search's trace, profile "older"): message 8 for A lies in A's mailbox, whose
  // chain ends at B; the service judges the page for B; A signs in; the page reaches B, and both act on 8. B held it at
  // the change of reader, so both may act.
  action pageForB: bool = oinitWith(true).then(oback("C")).then(ofan).then(osignin("C")).then(ofan)
    .then(ofinish("C", "B")).then(omsg("A")).then(osignin("B")).then(ofan)

  // Way (c): B's takeover of A has read A's list and noted A in B's record when B dies; C takes B (B to C at 4); then
  // B's takeover writes A to B (5), since A's list is still A's last entry. A's handover leads to B's older handover.
  // Message 6 for A lies in A's mailbox, and C, which holds A by its record, runs without it.
  action wayCInflight: bool = oinitWay("wayC").then(tStart("B", "A")).then(tNote("B", "A")).then(oend("B"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tWrite("B", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan)
  // A renewal of A's handover (4) after B was replaced by C (5) keeps the number 4, so A's chain still leads to C.
  action renewA: bool = oinitWay("wayRenew").then(otake("B", "A")).then(oend("B")).then(otake("C", "B"))
    .then(renRead("A")).then(renWrite("A"))
}
