// -*- mode: Bluespec; -*-
module way_a_held_1_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAHeldRuns.* from "./way_a_held_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { o' = o }
  run outUnansweredFaultTest = hKept.expect(VP1R)
  run signedInAgainReadsCaseTest =
    oinitHeld(true).then(oend("C")).then(tStart("D", "B")).then(tNote("D", "B")).then(tHeld("D", "B")).then(tOut("D", "B"))
      .then(osignin("B")).then(omsg("A")).then(ofan).then(ofan).then(oread("B", 8))
      .expect(VP2R and reached(o, 8) and not(OS.exclude(Set("B")).exists(r => handledBy(o, 8, r))) and not(canRead(o, "D", 8)))
  run resignedGoneReaderReplacedCaseTest = hGoneReader("pmhD").then(tStart("D", "C")).then(tNote("D", "C"))
    .then(otry("D", "C")).then(oread("D", 9)).expect(hProps and reached(o, 9))
  run lateWriteRepairedCaseTest = hLateWrite.then(tWrite("C", "A")).then(tDone("C", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(oread("C", 8))
    .expect(hProps and o.rec.looks == Set() and reached(o, 8) and walk(o, "A", o.last + 1).end == "C")
  // C first: C writes A→C (7); B's try then finds A at live C, which B's record does not name: nothing is written,
  // B's look is done, and B is told.
  run hDCFirstCaseTest = hD.then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(tNote("B", "A")).then(tHeld("B", "A")).then(tOut("B", "A"))
    .expect(hProps and not(noHeldB) and o.rec.looks == Set(("C", "B")) and walk(o, "A", o.last + 1).end == "C"
      and not(o.rec.names.get("B").contains("A")) and o.notices == Set(("B", "A", "C", true)))
  run hGLaterCaseTest = hG.then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 7))
    .expect(hProps and walk(o, "A", o.last + 1).end == "C" and o.dlv == Set((7, "C", "turn")))
  // F10 "out-whatever": A goes out of C's record although it names B; after B→C (7) A leads to C, which does not name
  // it, so nobody reads A's mailbox, and no look is open. P1 as first written holds (no live session holds A); VP1R
  // breaks.
  run outWhateverTest =
    hH.then(if (FAULT == "out-whatever") tOut("C", "A").then(otry("C", "B")).then(ofan).then(ofan) else noStep)
      .expect(VP1R)
  run p1EndSelfCaseTest = endSelf.then(tStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A")).then(ofan)
    .then(oread("C", 5)).expect(hProps and o.dlv == Set((5, "C", "turn")))
}
