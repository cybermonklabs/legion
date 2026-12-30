// -*- mode: Bluespec; -*-
module way_a_list_4_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAListRuns.* from "./way_a_list_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { o' = o }
  run lookEndsNowhereFaultTest =
    lNowhere.then(if (FAULT == "look-ends-nowhere") lEnd("A") else noStep).expect(LateWriteRepaired)
  // B comes back: the pass hands A to B, and B reads 5. C comes back: A→C (9) leads to C again, which needs no pass;
  // the look ends, and C reads 5. D comes back: D is not in the list but at the end of C's chain (C→D 8), so the look
  // moves to D, and D reads 5.
  run gone1BackBCaseTest = lGone1.then(roomOne).then(scriptReturn("B")).then(lPass("B", "A")).then(lNote("B", "A"))
    .then(lHeld("B", "A")).then(roomOne).then(lWrite("B", "A")).then(lEnd("A")).then(oread("B", 5))
    .expect(lProps and reached(o, 5) and walk(o, "A", o.last + 1).end == "B" and o.lk.get("A") == []
      and o.nwRun.get("A") == 0)
  // Fault "no-pass-on-return": a session that comes back does not take the look on. VP3L breaks in each state where
  // the return needs a pass; it does not need a quiet state. C's return needs none (the look ends), so the fault does
  // not touch it.
  run gone1BackBNoPassFaultTest = lGone1.then(roomOne).then(scriptReturn("B")).expect(VP3L)
  run gone1BackDNoPassFaultTest = lGone1.then(roomOne).then(scriptReturn("D")).expect(VP3L)
  run gone2BackDNoPassFaultTest = lGone2.then(roomOne).then(scriptReturn("D")).expect(VP3L)
  run markAtNoticeCaseTest = lMark.expect(lProps and quiet(o) and o.rec.marks.get("B") == Set("A")
    and o.notices.contains(("B", "A", "C", false)))
}
