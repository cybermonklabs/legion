// -*- mode: Bluespec; -*-
module way_a_held_7_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAHeldRuns.* from "./way_a_held_runs"

  run signedInAgainCaseTest = hKept.then(osignin("B")).expect(VP2R and toldOf(o, 7) and not(canRead(o, "D", 7)))
  // C comes back ("pmhDC") and reads 9 through B→C and its record naming B; or D replaces C (C→D at 10) and reads 9
  // through the chain B→C→D.
  run resignedGoneReaderBackCaseTest = hGoneReader("pmhDC").then(osignin("C")).then(oread("C", 9))
    .expect(hProps and reached(o, 9))
  run tailWrittenBackCaseTest = hTail.then(oread("C", 5))
    .expect(hProps and reached(o, 5) and walk(o, "A", o.last + 1).end == "C"
      and o.log.get(6) == { kind: "hand", sess: "A", to: "B", num: 6 } and o.log.get(7) == { kind: "hand", sess: "B", to: "C", num: 7 })
  run olderLeftFaultTest = hLateWrite.then(omsg("A")).then(ofan).then(ofan).then(ofan).expect(VP1R)
  run hDCaseTest = hD.expect(hProps and o.rec.looks == Set(("B", "A"), ("C", "A"), ("C", "B")))
  run hGCaseTest = hG.expect(hProps and not(noG) and o.rec.looks == Set() and not(o.rec.names.get("C").contains("A"))
    and o.notices == Set(("C", "A", "B", false)) and o.last == 5)
  run p1EndSelfStateCaseTest = endSelf.expect(hProps and quiet(o) and placedBy(o, 5, 2)
    and walk(o, "A", o.last + 1).end == "A")
}
