// -*- mode: Bluespec; -*-
module way_a_held_5_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAHeldRuns.* from "./way_a_held_runs"

  run keptNameCaseTest = hKept.expect(hProps and o.rec.marks.get("D") == Set("A") and not(canRead(o, "D", 7)))
  run resignedTakenAboveCaseTest = hResigned.then(oend("B")).then(tStart("D", "B")).then(tNote("D", "B"))
    .then(otry("D", "B")).then(pStart("C", "B")).then(tNote("C", "B")).then(tHeld("C", "B")).then(tOut("C", "B"))
    .expect(hProps and o.rec.looks == Set() and o.resigned == Set())
  // Fault own-list-ends-look: C's check takes B's own list as the end of the look, and no look for B is left.
  run ownListEndsLookTest = hOwnList.expect(ResignedLookKept)
  // The same case in "pmhDC": C comes back (its list at 6), so B's chain ends at running C; the pass moves the look to
  // C, whose try writes A→C (7); C reads A's message 8.
  run goneEndComesBackCaseTest = hGoneEndIn("pmhDC").then(osignin("C")).then(pMove1(1, "B", "A")).then(pMove2(1))
    .then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(oread("C", 8))
    .expect(hProps and o.rec.looks == Set() and reached(o, 8))
  run hCLateCaseTest = hC.expect(hProps and not(noLateLook) and o.rec.looks == Set(("B", "A")))
  run hFHoldCaseTest = hF.expect(hProps and o.rec.names.get("D").contains("A") and walk(o, "A", o.last + 1).end == "B"
    and not(canRead(o, "D", 9)) and o.copies.get(9).box == "B")
  run hILimitCaseTest = hI.expect(NoTakeLive and o.took == Set() and o.limit == Set(("B", "A"))
    and walk(o, "A", o.last + 1).end == "C")
}
