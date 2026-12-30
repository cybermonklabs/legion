// -*- mode: Bluespec; -*-
module way_a_list_2_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAListRuns.* from "./way_a_list_runs"

  run unfWrittenAgainCaseTest = lStale.then(oread("C", 8))
    .expect(lProps and reached(o, 8) and o.unf.get("C") == Set("A", "B"))
  run unfWriteSkippedFaultTest = lStale.expect(NoStrandedL)
  run readerRecordCaseTest = lNoRecord.then(oread("B", 5))
    .expect(lProps and reached(o, 5) and o.rec.names.get("B").contains("A"))
  run listExceptionSigninOnlyFaultTest = lLate.expect(NoTakeLive)
  // The reader gone for good: C ends too before the five minutes. After them the look stays with nobody there, and the
  // state is quiet: 8 counts as placed, since no live session holds A.
  run fiveReaderGoneCaseTest = lWait.then(oend("C")).then(ofive("B"))
    .expect(lProps and quiet(o) and o.lk.get("B") == ["C"] and placedBy(o, 8, 2))
  run gone2BackDCaseTest = lGone2Mail.then(roomOne).then(scriptReturn("D")).then(lPass("D", "B"))
    .then(lNote("D", "B")).then(lHeld("D", "B")).then(roomOne).then(lWrite("D", "B")).then(lEnd("B"))
    .then(oread("D", 12)).then(oread("D", 13))
    .expect(lProps and reached(o, 12) and reached(o, 13) and walk(o, "A", o.last + 1).end == "D"
      and o.lk.get("B") == [])
}
