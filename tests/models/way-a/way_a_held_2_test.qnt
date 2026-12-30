// -*- mode: Bluespec; -*-
module way_a_held_2_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAHeldRuns.* from "./way_a_held_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { o' = o }
  run readNamedMailFaultTest = hKept.then(if (FAULT == "read-named-mail") ofetch("D", 7) else noStep).expect(VP2R)
  run resignedLookKeptCaseTest = hResigned.then(oend("B")).then(omsg("B")).then(ofan).then(ofan).then(ofan)
    .then(pStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B")).then(oread("C", 7))
    .expect(hProps and o.rec.looks == Set() and reached(o, 7))
  run goneEndWaitsCaseTest = hGoneEnd.expect(hProps and o.rec.looks == Set(("B", "A")))
  run hACaseTest = hA.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tStop("C", "A")).then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(oread("C", 6)).expect(hProps and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))
  // (e) B ends once more after it took A back, and nobody replaces it: C's look for B, noted at B's sign-in, writes
  // B→C (8) and brings A; A's next try finds A at C; message 9 for A comes to C.
  run hECaseTest = hDB.then(oend("B")).then(pStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(pStart("C", "A")).then(tNote("C", "A")).then(tHeld("C", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(ofan).then(oread("C", 9))
    .expect(hProps and not(noE) and o.rec.looks == Set() and o.dlv == Set((9, "C", "turn")))
  run hHCaseTest = hH.then(otry("C", "B")).then(pStart("C", "A")).then(tNote("C", "A")).then(tHeld("C", "A"))
    .then(ofan).then(ofan).then(oread("C", 5))
    .expect(hProps and o.rec.looks == Set() and o.rec.names.get("C").contains("A") and o.dlv == Set((5, "C", "turn")))
  // F11 "done-while-named": A's look is done while C's record names B; B goes out; D ends; C holds A for ever, and
  // A's chain ends at D. Message 7 for A lies in D's mailbox, and C, a running holder of A without the mark, keeps
  // P1's third place from applying: P1 breaks.
  run doneWhileNamedTest =
    hH2.then(otry("D", "B")).then(tHeld("C", "B")).then(tOut("C", "B")).then(oend("D")).then(omsg("A")).then(ofan)
      .then(ofan).then(ofan)
      .expect(VP1R)
  run p1EndGoneCaseTest = endGone.then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B")).then(ofan)
    .then(ofan).then(oread("C", 5)).expect(hProps and o.rec.names.get("C").contains("A") and o.dlv == Set((5, "C", "turn")))
}
