// -*- mode: Bluespec; -*-
module way_a_list_1_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAListRuns.* from "./way_a_list_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { o' = o }
  // Fault (a) "unf-before-hand": the note puts A into B's `unfinished` before the handover; B's heartbeat reads that A
  // leads to A itself and decides to take A out; the handover lands; the heartbeat's write finds its version; the look
  // ends with no later write: 5 waits in A's mailbox, which B no longer reads.
  run unfBeforeHandFaultTest =
    lRace
      .then(if (FAULT == "unf-before-hand") hbRead("B").then(lHeld("B", "A")).then(lWrite("B", "A"))
        .then(hbWrite("B")).then(lEnd("A")) else noStep)
      .expect(NoStrandedL)
  run signinOverHandCaseTest = lOver.then(osignin("B")).then(oread("B", 5)).expect(lProps and reached(o, 5))
  // To its end: A's message 12 comes while A leads nowhere and waits in A's mailbox; the look for A, for C, stays, and
  // C's reader is D, so D's pass writes A→D (13); the looks end; D reads 12 once and gets its notice. Two places more
  // than the search allows (`roomOne`).
  run lateWriteToEndCaseTest = lLate.then(roomOne).then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan)
    .then(ofan).then(ofan).then(lPass("D", "A")).then(lNote("D", "A")).then(lHeld("D", "A")).then(roomOne)
    .then(lWrite("D", "A")).then(lEnd("A")).then(lEnd("B")).then(lEnd("C")).then(oread("D", 12)).then(obeat("D", "A"))
    .expect(lProps and quiet(o) and o.dlv == Set((12, "D", "turn"))
      and o.notices.exists(m => m._1 == "D" and m._2 == "A") and o.lateMax == 1 and o.took == Set())
  run listExceptionSigninOnlyFaultTest = lLate.expect(NoTakeLive)
  // B comes back: the pass hands A to B, and B reads 5. C comes back: A→C (9) leads to C again, which needs no pass;
  // the look ends, and C reads 5. D comes back: D is not in the list but at the end of C's chain (C→D 8), so the look
  // moves to D, and D reads 5.
  run gone1BackBCaseTest = lGone1.then(roomOne).then(scriptReturn("B")).then(lPass("B", "A")).then(lNote("B", "A"))
    .then(lHeld("B", "A")).then(roomOne).then(lWrite("B", "A")).then(lEnd("A")).then(oread("B", 5))
    .expect(lProps and reached(o, 5) and walk(o, "A", o.last + 1).end == "B" and o.lk.get("A") == []
      and o.nwRun.get("A") == 0)
  run noteAfterNoticeCaseTest = lNoteLate.expect(lProps and quiet(o) and o.rec.marks.get("D") == Set("A", "B")
    and o.notices.contains(("D", "B", "C", false)))
}
