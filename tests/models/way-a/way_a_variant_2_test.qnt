// -*- mode: Bluespec; -*-
module way_a_variant_2_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAVariantRuns.* from "./way_a_variant_runs"

  run vACaseTest = vA.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tStop("C", "A")).then(pStart("C", "A")).then(tNote("C", "A")).then(tWrite("C", "A")).then(tCheck("C", "A"))
    .then(oread("C", 6)).expect(VP1 and VP2 and VP2Literal and VP3 and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))
  run vCLateCaseTest = vC.expect(not(noLateLook) and o.rec.looks == Set(("B", "A")) and VP3)
  run vDCaseTest = vD.then(pMove2(2)).expect(o.rec.looks.contains(("B", "A")))
  // F2 "chain-before-write": B's look counts as done by what B's entry was at the note.
  run chainBeforeWriteTest = vA.expect(VP1)
  // F4 "delete-before-write": the replica stops between its two steps; no look is left.
  run deleteBeforeWriteTest = vA.then(pMove1(1, "B", "A")).then(mStop(1)).expect(VP1)
  run doneAnybodyLookCaseTest =
    doneAnybodyOrder.expect(o.rec.looks.contains(("B", "A")) and walk(o, "A", o.last + 1).end == "C")
}
