// -*- mode: Bluespec; -*-
module way_a_held_2_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAHeldRuns.* from "./way_a_held_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { o' = o }
  run readNamedMailFaultTest = hKept.then(if (FAULT == "read-named-mail") ofetch("D", 7) else noStep).expect(VP2R)
  // The service judges a page of 7 for C, C moves back to the old path before the page, then gets it and acts on it;
  // its receipt, judged anew, moves nothing, and the move back has told C's agent of 7.
  run lookThenMoveBackCaseTest = oinitHeld(true).then(omsg("A")).then(ofan).then(olook("C", 7)).then(oback("C"))
    .then(opage("C", 7)).then(ogive("C", 7)).then(orcpt("C", 7)).expect(hProps and not(o.conf.contains(7)) and toldOf(o, 7))
  run ownListKeepsLookCaseTest = hOwnList.then(ofan).then(ofan).then(pMove1(1, "C", "B")).then(pMove2(1))
    .then(pStart("D", "B")).then(tNote("D", "B")).then(tHeld("D", "B")).then(roomOne).then(tWrite("D", "B"))
    .then(tDone("D", "B")).then(oread("D", 8))
    .expect(hProps and o.rec.looks == Set() and o.resigned == Set() and reached(o, 8))
  run hAWaitCaseTest = hA.expect(hProps and not(noOlderTarget) and o.rec.looks == Set(("B", "A")))
  run hDBFirstCaseTest = hDB.expect(hProps and walk(o, "A", o.last + 1).end == "B" and o.rec.names.get("C").contains("A")
    and o.rec.looks == Set(("C", "A"), ("C", "B")) and activeLooks(o) == Set() and o.notices == Set())
  run hHStayCaseTest = hH.expect(hProps and not(noHStay) and o.rec.names.get("C").contains("A"))
  // F11 "done-while-named": A's look is done while C's record names B; B goes out; D ends; C holds A for ever, and
  // A's chain ends at D. Message 7 for A lies in D's mailbox, and C, a running holder of A without the mark, keeps
  // P1's third place from applying: P1 breaks.
  run doneWhileNamedTest =
    hH2.then(otry("D", "B")).then(tHeld("C", "B")).then(tOut("C", "B")).then(oend("D")).then(omsg("A")).then(ofan)
      .then(ofan).then(ofan)
      .expect(VP1R)
  run p1EndGoneStateCaseTest = endGone.expect(hProps and quiet(o) and placedBy(o, 5, 2)
    and walk(o, "A", o.last + 1).end == "B")
}
