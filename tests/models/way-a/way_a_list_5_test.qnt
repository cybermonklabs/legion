// -*- mode: Bluespec; -*-
module way_a_list_5_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAListRuns.* from "./way_a_list_runs"

  run unfAfterHandCaseTest = lRace.then(lHeld("B", "A")).then(lWrite("B", "A")).then(lEnd("A")).then(oread("B", 5))
    .expect(lProps and reached(o, 5) and o.unf.get("B") == Set("A"))
  run firstGoneCaseTest = lFirstGone.then(lPass("C", "A")).then(lTry("C", "A")).then(lEnd("A"))
    .expect(lProps and o.lk.get("A") == [] and o.notices.contains(("B", "A", "C", true))
      and walk(o, "A", o.last + 1).end == "C")
  run walkStopsFirstFaultTest = lFirstGone.expect(VP3L)
  run fivePassCaseTest = lWait.then(ofive("B"))
    .expect(lProps and not(wait5(o)) and passable(o, "B") and passTo(o, "B") == "C")
  run gone2BackDCaseTest = lGone2Mail.then(roomOne).then(scriptReturn("D")).then(lPass("D", "B"))
    .then(lNote("D", "B")).then(lHeld("D", "B")).then(roomOne).then(lWrite("D", "B")).then(lEnd("B"))
    .then(oread("D", 12)).then(oread("D", 13))
    .expect(lProps and reached(o, 12) and reached(o, 13) and walk(o, "A", o.last + 1).end == "D"
      and o.lk.get("B") == [])
}
