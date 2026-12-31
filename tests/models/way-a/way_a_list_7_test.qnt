// -*- mode: Bluespec; -*-
module way_a_list_7_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAListRuns.* from "./way_a_list_runs"

  run unfWrittenAgainCaseTest = lStale.then(oread("C", 8))
    .expect(lProps and reached(o, 8) and o.unf.get("C") == Set("A", "B"))
  run readerRecordCaseTest = lNoRecord.then(oread("B", 5))
    .expect(lProps and reached(o, 5) and o.rec.names.get("B").contains("A"))
  // Planted fault "look-done-with-write": C's look for A is done with the write at 11; A stays nowhere.
  run lookDoneWithWriteFaultTest = lLate.expect(LateLookOpen)
  run gone1StateCaseTest = lGone1.expect(lProps and quiet(o) and placedBy(o, 5, 2) and walk(o, "A", o.last + 1).dead
    and o.lk.get("A") == ["C", "B"] and OS.forall(s => not(o.live.get(s))) and o.nwMax == 1)
  run markAtNoticeCaseTest = lMark.expect(lProps and quiet(o) and o.rec.marks.get("B") == Set("A")
    and o.notices.contains(("B", "A", "C", false)))
}
