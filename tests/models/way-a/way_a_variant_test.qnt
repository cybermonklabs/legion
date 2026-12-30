// -*- mode: Bluespec; -*-
// Scripted runs of the variant "pass-moves". Each passes on the form; each fault's run fails on its fault's copy.
module way_a_variant_test {
  import wayAOpenBoth.* from "./way_a_open_both"

  action oread(r: str, p: int): bool = ofetch(r, p).then(ogive(r, p)).then(orcpt(r, p))
  // (a) WayC, the holder replaced mid-handover: A→B (5) lands above B→C (4); the look (B, A) stays, message 6 for A
  // lies in A's mailbox. The pass moves the look to C, writes A→C (7), and C reads 6.
  action vA: bool = oinitWay("pm").then(tStart("B", "A")).then(oend("B")).then(tNote("B", "A"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
    .then(tWrite("B", "A")).then(tCheck("B", "A")).then(omsg("A")).then(ofan).then(ofan).then(ofan)
  run vAOrphanCaseTest = vA.expect(not(noOlderTarget) and o.rec.looks == Set(("B", "A")) and VP3
    and o.copies.get(6) == { name: "A", box: "A", dead: true })
  run vACaseTest = vA.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tStop("C", "A")).then(pStart("C", "A")).then(tNote("C", "A")).then(tWrite("C", "A")).then(tCheck("C", "A"))
    .then(oread("C", 6)).expect(VP1 and VP2 and VP2Literal and VP3 and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))
  // (b) The retry way: B's takeover stops after the note, C takes B, and the pass moves the look instead of writing
  // A→B over B→C.
  run vBCaseTest = oinitWay("pm").then(tStart("B", "A")).then(tNote("B", "A")).then(tStop("B", "A")).then(oend("B"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
    .then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A")).then(tWrite("C", "A"))
    .then(tCheck("C", "A")).then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 6))
    .expect(VP1 and VP2 and noRetryOlder and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))
  // (c) The late look: C closes B's record; B's late service writes (B, A), closes A's record and is refused at the
  // note; B→C (4) is written; the pass moves (B, A) to C.
  action vC: bool = oinitWay("pm").then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
  run vCLateCaseTest = vC.expect(not(noLateLook) and o.rec.looks == Set(("B", "A")) and VP3)
  run vCCaseTest = vC.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tWrite("C", "A")).then(tCheck("C", "A"))
    .expect(VP1 and VP2 and o.rec.looks == Set() and walk(o, "A", o.last + 1).end == "C"
      and o.rec.names.get("C").contains("A"))
  // (d) Two passes move (B, A) at once; B signs in again and asks for A, a new look (B, A); the late pass's delete
  // leaves the new look.
  action vD: bool = oinitWay("pmD").then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B")).then(pMove1(1, "B", "A"))
    .then(pMove1(2, "B", "A")).then(pMove2(1)).then(osignin("B")).then(tStart("B", "A"))
  run vDCaseTest = vD.then(pMove2(2)).expect(o.rec.looks.contains(("B", "A")))
  // Then the takeovers of A by C and by B both finish: two live sessions hold A, and A's chain ends at one of them.
  run vDEndFindingTest = vD.then(pMove2(2)).then(pStart("C", "A")).then(tNote("C", "A")).then(tWrite("C", "A"))
    .then(tCheck("C", "A")).then(tNote("B", "A")).then(tWrite("B", "A")).then(pStart("B", "A")).then(tNote("B", "A"))
    .then(tWrite("B", "A")).then(tCheck("B", "A")).expect(quiet(o) and not(VP2) and walk(o, "A", o.last + 1).end == "B"
      and VP2R and not(NoTakeLive))
  // F7 "done-at-write": the design's step; the WayC wait comes back.
  run doneAtWriteTest =
    oinitWay("pm").then(tStart("B", "A")).then(oend("B")).then(tNote("B", "A")).then(tStart("C", "B"))
      .then(tNote("C", "B")).then(tWrite("C", "B")).then(tWrite("B", "A")).then(omsg("A")).then(ofan).then(ofan)
      .then(ofan)
      .expect(VP1)
  // F2 "chain-before-write": B's look counts as done by what B's entry was at the note.
  run chainBeforeWriteTest = vA.expect(VP1)
  // F3 "replaced-left-alone": nobody takes the look on.
  run replacedLeftAloneTest = vA.expect(VP3)
  // F4 "delete-before-write": the replica stops between its two steps; no look is left.
  run deleteBeforeWriteTest = vA.then(pMove1(1, "B", "A")).then(mStop(1)).expect(VP1)
}
