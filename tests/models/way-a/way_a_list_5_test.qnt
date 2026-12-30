// -*- mode: Bluespec; -*-
module way_a_list_5_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAListRuns.* from "./way_a_list_runs"

  run nowhereKeepsLookCaseTest = lNowhere.then(lPass("D", "A")).then(lTry("D", "A")).then(lEnd("A"))
    .expect(lProps and walk(o, "A", o.last + 1).end == "D" and o.unf.get("D").contains("A"))
  run walkStopsFirstFaultTest = lFirstGone.expect(VP3L)
  run lateWriteStateCaseTest = lLate.expect(lProps and o.limit == Set(("D", "A")) and o.lateNames == Set("A")
    and walk(o, "A", o.last + 1).dead and o.lk.get("A") == ["C"])
  run gone1BackCCaseTest = lGone1.then(roomOne).then(scriptReturn("C")).then(lEnd("A")).then(oread("C", 5))
    .expect(lProps and reached(o, 5) and walk(o, "A", o.last + 1).end == "C" and o.lk.get("A") == [])
  // Fault "look-end-silent": no notice, so no mark; B holds A unanswered, and VP1R breaks.
  run lookEndSilentFaultTest = lMark.expect(VP1R)
  run twoTriesOneStallCaseTest = lTwoTries.expect(lProps and o.nwMax == 1 and o.last == 7
    and walk(o, "A", o.last + 1).dead and o.procSt.get(("B", "A")) == "idle")
}
