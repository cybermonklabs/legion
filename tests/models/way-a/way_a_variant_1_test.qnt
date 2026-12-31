// -*- mode: Bluespec; -*-
module way_a_variant_1_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAVariantRuns.* from "./way_a_variant_runs"

  run vAOrphanCaseTest = vA.expect(not(noOlderTarget) and o.rec.looks == Set(("B", "A")) and VP3
    and o.copies.get(6) == { name: "A", box: "A", dead: true })
  // (b) The retry way: B's takeover stops after the note, C takes B, and the pass moves the look instead of writing
  // A→B over B→C.
  run vBCaseTest = oinitWay("pm").then(tStart("B", "A")).then(tNote("B", "A")).then(tStop("B", "A")).then(oend("B"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
    .then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A")).then(tWrite("C", "A"))
    .then(tCheck("C", "A")).then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 6))
    .expect(VP1 and VP2 and noRetryOlder and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))
  run vCCaseTest = vC.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tWrite("C", "A")).then(tCheck("C", "A"))
    .expect(VP1 and VP2 and o.rec.looks == Set() and walk(o, "A", o.last + 1).end == "C"
      and o.rec.names.get("C").contains("A"))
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
  // F3 "replaced-left-alone": nobody takes the look on.
  run replacedLeftAloneTest = vA.expect(VP3)
}
