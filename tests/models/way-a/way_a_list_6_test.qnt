// -*- mode: Bluespec; -*-
module way_a_list_6_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAListRuns.* from "./way_a_list_runs"

  // The first one was replaced: D takes B over (B→D 5); the pass hands A to D, B's reader (6), and C gets its gap.
  run firstReplacedCaseTest = lFirstGone.then(lAsk("D", "B")).then(lTry("D", "B")).then(lEnd("B")).then(lPass("D", "A"))
    .then(lTry("D", "A")).then(lEnd("A"))
    .expect(lProps and walk(o, "A", o.last + 1).end == "D" and o.notices.contains(("C", "A", "D", true)))
  run noReaderRecordFaultTest = lNoRecord.expect(NoStrandedL)
  run noReaderRecordReplacedFaultTest =
    lNoRecord.then(oend("B")).then(lAsk("C", "B")).then(lTry("C", "B")).then(lEnd("B")).expect(NoStrandedL)
  // The reader gone for good: C ends too before the five minutes. After them the look stays with nobody there, and the
  // state is quiet: 8 counts as placed, since no live session holds A.
  run fiveReaderGoneCaseTest = lWait.then(oend("C")).then(ofive("B"))
    .expect(lProps and quiet(o) and o.lk.get("B") == ["C"] and placedBy(o, 8, 2))
  run gone2BackCCaseTest = lGone2Mail.then(roomOne).then(scriptReturn("C")).then(lEnd("B"))
    .then(oread("C", 12)).then(oread("C", 13))
    .expect(lProps and reached(o, 12) and reached(o, 13) and walk(o, "A", o.last + 1).end == "C"
      and o.lk.get("B") == [])
}
