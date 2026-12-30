// -*- mode: Bluespec; -*-
module way_a_list_3_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAListRuns.* from "./way_a_list_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { o' = o }
  run signinOverHandCaseTest = lOver.then(osignin("B")).then(oread("B", 5)).expect(lProps and reached(o, 5))
  run outOverHandFaultTest =
    lOver.then(if (FAULT == "out-over-hand") hbRead("B").then(osignin("B")).then(hbWrite("B")) else noStep)
      .expect(NoStrandedL)
  // To its end: A's message 12 comes while A leads nowhere and waits in A's mailbox; the look for A, for C, stays, and
  // C's reader is D, so D's pass writes A→D (13); the looks end; D reads 12 once and gets its notice. Two places more
  // than the search allows (`roomOne`).
  run lateWriteToEndCaseTest = lLate.then(roomOne).then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan)
    .then(ofan).then(ofan).then(lPass("D", "A")).then(lNote("D", "A")).then(lHeld("D", "A")).then(roomOne)
    .then(lWrite("D", "A")).then(lEnd("A")).then(lEnd("B")).then(lEnd("C")).then(oread("D", 12)).then(obeat("D", "A"))
    .expect(lProps and quiet(o) and o.dlv == Set((12, "D", "turn"))
      and o.notices.exists(m => m._1 == "D" and m._2 == "A") and o.lateMax == 1 and o.took == Set())
  // Fault "five-never": the five minutes never come; B's look waits for ever, and no state of it is quiet.
  run fiveNeverFaultTest = lWait.expect(FiveComes)
  run gone1StateCaseTest = lGone1.expect(lProps and quiet(o) and placedBy(o, 5, 2) and walk(o, "A", o.last + 1).dead
    and o.lk.get("A") == ["C", "B"] and OS.forall(s => not(o.live.get(s))) and o.nwMax == 1)
  run gone2BackCCaseTest = lGone2Mail.then(roomOne).then(scriptReturn("C")).then(lEnd("B"))
    .then(oread("C", 12)).then(oread("C", 13))
    .expect(lProps and reached(o, 12) and reached(o, 13) and walk(o, "A", o.last + 1).end == "C"
      and o.lk.get("B") == [])
}
