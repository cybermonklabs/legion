// -*- mode: Bluespec; -*-
module way_a_list_1_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAListRuns.* from "./way_a_list_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { o' = o }
  run unfAfterHandCaseTest = lRace.then(lHeld("B", "A")).then(lWrite("B", "A")).then(lEnd("A")).then(oread("B", 5))
    .expect(lProps and reached(o, 5) and o.unf.get("B") == Set("A"))
  // Fault (a) "unf-before-hand": the note puts A into B's `unfinished` before the handover; B's heartbeat reads that A
  // leads to A itself and decides to take A out; the handover lands; the heartbeat's write finds its version; the look
  // ends with no later write: 5 waits in A's mailbox, which B no longer reads.
  run unfBeforeHandFaultTest =
    lRace
      .then(if (FAULT == "unf-before-hand") hbRead("B").then(lHeld("B", "A")).then(lWrite("B", "A"))
        .then(hbWrite("B")).then(lEnd("A")) else noStep)
      .expect(NoStrandedL)
  // The first one was replaced: D takes B over (B→D 5); the pass hands A to D, B's reader (6), and C gets its gap.
  run firstReplacedCaseTest = lFirstGone.then(lAsk("D", "B")).then(lTry("D", "B")).then(lEnd("B")).then(lPass("D", "A"))
    .then(lTry("D", "A")).then(lEnd("A"))
    .expect(lProps and walk(o, "A", o.last + 1).end == "D" and o.notices.contains(("C", "A", "D", true)))
  // Planted fault "look-done-with-write": C's look for A is done with the write at 11; A stays nowhere.
  run lookDoneWithWriteFaultTest = lLate.expect(LateLookOpen)
  run fivePassCaseTest = lWait.then(ofive("B"))
    .expect(lProps and not(wait5(o)) and passable(o, "B") and passTo(o, "B") == "C")
  run gone2StateCaseTest = lGone2.expect(lProps and quiet(o) and walk(o, "A", o.last + 1).dead
    and walk(o, "B", o.last + 1).dead and o.lk.get("A") == [] and o.lk.get("B") == ["D", "C"]
    and OS.forall(s => not(o.live.get(s))) and o.nwMax == 1)
}
