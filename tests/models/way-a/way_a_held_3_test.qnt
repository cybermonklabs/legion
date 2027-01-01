// -*- mode: Bluespec; -*-
module way_a_held_3_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAHeldRuns.* from "./way_a_held_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { o' = o }
  // Fault P2B: B signs in again, A's message 8 lies in B's mailbox; C's record names B, so the service hands C a page
  // of it: P2 fails.
  run judgeByNamesFaultTest =
    oinitHeld(true).then(osignin("B")).then(omsg("A")).then(ofan).then(ofan)
      .then(if (FAULT == "judge-by-names") ofetch("C", 8) else noStep)
      .expect(VP2R)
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
  // F9 "write-over-live": after (d) with C first, B's try goes on although A leads to live C; its first write fails
  // on A's last entry, the pass tries again and writes A→B (8).
  run writeOverLiveTest =
    hD.then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A")).then(tNote("B", "A")).then(tHeld("B", "A"))
      .then(if (FAULT == "write-over-live") tWrite("B", "A").then(pStart("B", "A")).then(tNote("B", "A"))
        .then(tHeld("B", "A")).then(tWrite("B", "A")) else noStep)
      .expect(NoTakeLive)
  run p1EndGoneCaseTest = endGone.then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B")).then(ofan)
    .then(ofan).then(oread("C", 5)).expect(hProps and o.rec.names.get("C").contains("A") and o.dlv == Set((5, "C", "turn")))
}
