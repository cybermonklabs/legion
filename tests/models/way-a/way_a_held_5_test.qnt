// -*- mode: Bluespec; -*-
module way_a_held_5_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAHeldRuns.* from "./way_a_held_runs"

  run replacerReadsCaseTest = hKept.then(tStart("D", "C")).then(tNote("D", "C")).then(otry("D", "C")).then(oread("D", 7))
    .expect(hProps and reached(o, 7))
  run resignedGoneReaderCaseTest = hGoneReader("pmhD")
    .expect(hProps and o.rec.looks == Set() and o.resigned == Set() and walk(o, "B", o.last + 1).end == "C")
  // Fault own-list-ends-look: C's check takes B's own list as the end of the look, and no look for B is left.
  run ownListEndsLookTest = hOwnList.expect(ResignedLookKept)
  run writtenBackCaseTest = hWritten.then(oread("C", 11))
    .expect(hProps and reached(o, 11) and walk(o, "A", o.last + 1).end == "C"
      and o.log.get(7) == { kind: "list", sess: "C", to: "", num: 7 } and o.log.get(8) == { kind: "list", sess: "D", to: "", num: 8 }
      and o.log.get(9) == { kind: "hand", sess: "A", to: "B", num: 5 } and o.log.get(10) == { kind: "hand", sess: "B", to: "C", num: 6 })
  run hCCaseTest = hC.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(otry("C", "A"))
    .expect(hProps and o.rec.looks == Set() and walk(o, "A", o.last + 1).end == "C" and o.rec.names.get("C").contains("A"))
  // When B is gone, the pass moves C's look for B to D, which writes B→D (10) and reads 9.
  run hFCaseTest = hF.then(oend("B")).then(pMove1(1, "C", "B")).then(pMove2(1)).then(pStart("D", "B"))
    .then(tNote("D", "B")).then(otry("D", "B")).then(ofan).then(oread("D", 9))
    .expect(hProps and not(noF) and o.rec.looks == Set() and o.dlv == Set((9, "D", "turn")))
  run hICaseTest = hI.then(tDone("C", "A")).then(obeat("B", "A")).then(ofan).then(oread("B", 8))
    .expect(hProps and quiet(o) and o.notices == Set(("B", "A", "C", true)) and o.dlv == Set((8, "B", "turn")))
}
