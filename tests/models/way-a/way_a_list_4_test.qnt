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
  run fiveWaitCaseTest = lWait.expect(lProps and wait5(o) and not(quiet(o)) and fiveDue(o, "B"))
  run gone2StateCaseTest = lGone2.expect(lProps and quiet(o) and walk(o, "A", o.last + 1).dead
    and walk(o, "B", o.last + 1).dead and o.lk.get("A") == [] and o.lk.get("B") == ["D", "C"]
    and OS.forall(s => not(o.live.get(s))) and o.nwMax == 1)
  // Fault "look-end-silent": no notice, so no mark; B holds A unanswered, and VP1R breaks.
  run lookEndSilentFaultTest = lMark.expect(VP1R)
  run noteAfterNoticeSilentFaultTest = lNoteLate.expect(VP1R)
}
