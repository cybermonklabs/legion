// -*- mode: Bluespec; -*-
// Scripted runs of the variant "pass-moves". Each passes on the form; each fault's run fails on its fault's copy.
module wayAVariantRuns {
  import wayAOpenBoth.* from "./way_a_open_both"

  action oread(r: str, p: int): bool = ofetch(r, p).then(ogive(r, p)).then(orcpt(r, p))
  // (a) WayC, the holder replaced mid-handover: A→B (5) lands above B→C (4); the look (B, A) stays, message 6 for A
  // lies in A's mailbox. The pass moves the look to C, writes A→C (7), and C reads 6.
  action vA: bool = oinitWay("pm").then(tStart("B", "A")).then(oend("B")).then(tNote("B", "A"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
    .then(tWrite("B", "A")).then(tCheck("B", "A")).then(omsg("A")).then(ofan).then(ofan).then(ofan)
  // (c) The late look: C closes B's record; B's late service writes (B, A), closes A's record and is refused at the
  // note; B→C (4) is written; the pass moves (B, A) to C.
  action vC: bool = oinitWay("pm").then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
  // (d) Two passes move (B, A) at once; B signs in again and asks for A, a new look (B, A); the late pass's delete
  // leaves the new look.
  action vD: bool = oinitWay("pmD").then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B")).then(pMove1(1, "B", "A"))
    .then(pMove1(2, "B", "A")).then(pMove2(1)).then(osignin("B")).then(tStart("B", "A"))
  // Fault F1 "done-anybody" (J1) breaks no property in this order: B writes A→B (4), C takes the ended B (B→C, 5), and
  // B's look for A is then checked: A's chain ends at C. The form keeps the look open. The fault ends it, but C's
  // takeover of B copied B's closed record with A in it, so C holds A and reads A's message 6, and VP1, VP2 and VP3
  // hold.
  action doneAnybodyOrder: bool = oinitWay("pm").then(tStart("B", "A")).then(tNote("B", "A")).then(tWrite("B", "A"))
    .then(oend("B")).then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
    .then(tCheck("B", "A"))
}
