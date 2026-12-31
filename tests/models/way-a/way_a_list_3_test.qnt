// -*- mode: Bluespec; -*-
module way_a_list_3_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAListRuns.* from "./way_a_list_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { o' = o }
  run outOverHandFaultTest =
    lOver.then(if (FAULT == "out-over-hand") hbRead("B").then(osignin("B")).then(hbWrite("B")) else noStep)
      .expect(NoStrandedL)
  run gone1BackDCaseTest = lGone1.then(roomOne).then(scriptReturn("D")).then(lPass("D", "A")).then(lNote("D", "A"))
    .then(lHeld("D", "A")).then(roomOne).then(lWrite("D", "A")).then(lEnd("A")).then(oread("D", 5))
    .expect(lProps and reached(o, 5) and walk(o, "A", o.last + 1).end == "D" and o.lk.get("A") == [])
  // Fault "no-pass-on-return": a session that comes back does not take the look on. VP3L breaks in each state where
  // the return needs a pass; it does not need a quiet state. C's return needs none (the look ends), so the fault does
  // not touch it.
  run gone1BackBNoPassFaultTest = lGone1.then(roomOne).then(scriptReturn("B")).expect(VP3L)
  run gone1BackDNoPassFaultTest = lGone1.then(roomOne).then(scriptReturn("D")).expect(VP3L)
  run gone2BackDNoPassFaultTest = lGone2.then(roomOne).then(scriptReturn("D")).expect(VP3L)
  // Two stalls make two writes to nowhere in a row, with no fault: C's try writes A→C (6) after D's try wrote C→D (5);
  // D ends, so the pass hands A to B, whose try starts after that write and reads 6; B ends, and dead D's try writes
  // B→D (7); B's try writes A→B (8), which leads nowhere again. All four are gone.
  run secondTryAfterWriteCaseTest = oinitListP(false).then(lAsk("C", "A")).then(lNote("C", "A")).then(lHeld("C", "A"))
    .then(lAsk("B", "A")).then(oend("C")).then(lAsk("D", "C")).then(lTry("D", "C")).then(lWrite("C", "A"))
    .then(oend("D")).then(lPass("B", "A")).then(lNote("B", "A")).then(lHeld("B", "A")).then(oend("B"))
    .then(lAsk("D", "B")).then(lTry("D", "B")).then(lWrite("B", "A"))
    .expect(lProps and o.nwMax == 2 and o.last == 8 and walk(o, "A", o.last + 1).dead
      and OS.forall(s => not(o.live.get(s))))
}
