// -*- mode: Bluespec; -*-
module way_a_held_4_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAHeldRuns.* from "./way_a_held_runs"

  run unversionedDeleteHeldTest =
    hResigned.then(oend("B")).then(omsg("B")).then(ofan).then(ofan).then(ofan).expect(ResignedLookKept)
  // Two orders on hResigned. (1) C ends and D replaces C (C→D at 7) while B runs; the pass moves the look to D, which
  // stands for D, the end of C's chain. (2) B ends and D takes B over above B's sign-in (B→D at 7), so the look for C
  // may go: C's try finds B at running D, which C's record does not name, and the look ends.
  run resignedReplacedReaderCaseTest = hResigned.then(oend("C")).then(tStart("D", "C")).then(tNote("D", "C"))
    .then(otry("D", "C")).then(pMove1(1, "C", "B")).then(pMove2(1))
    .expect(hProps and o.rec.looks == Set(("D", "B")) and o.resigned == Set(("B", "C", 6)))
  run goneEndReplacedCaseTest = hGoneEnd.then(tStart("D", "C")).then(tNote("D", "C")).then(otry("D", "C"))
    .then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("D", "A")).then(tNote("D", "A")).then(otry("D", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(oread("D", 8))
    .expect(hProps and o.rec.looks == Set() and reached(o, 8))
  // (b) The retry way: B's takeover stops after the note, C takes B, and the pass moves the look; C writes A→C.
  run hBCaseTest = oinitWay("pmh").then(tStart("B", "A")).then(tNote("B", "A")).then(tStop("B", "A")).then(oend("B"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 6))
    .expect(hProps and noRetryOlder and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))
  // The same from A replaced by B and B by C: B's sign-in (7) takes A back; B ends; C's look writes B→C (8).
  run hE2CaseTest = oinitHeld(true).then(osignin("B")).then(oend("B")).then(pStart("C", "B")).then(tNote("C", "B"))
    .then(otry("C", "B")).then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 9))
    .expect(hProps and not(noE) and o.dlv == Set((9, "C", "turn")))
  run hH2CaseTest = hH2.then(otry("D", "B")).then(tHeld("C", "B")).then(tOut("C", "B")).then(pStart("C", "A"))
    .then(tNote("C", "A")).then(tHeld("C", "A")).then(tOut("C", "A")).then(oend("D"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan)
    .expect(hProps and VP1R and not(noH2) and o.rec.looks == Set() and not(o.rec.names.get("C").contains("A")))
  run lateHandoverExceptionCaseTest = hLate.expect(NoTakeLive and o.limit == Set(("D", "A"))
    and o.pend == Set(("D", "A")) and o.lateMax == 1 and walk(o, "A", o.last + 1).dead)
  run exceptionSigninOnlyFaultTest = hLate.expect(NoTakeLive)
}
