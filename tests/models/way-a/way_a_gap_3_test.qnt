// -*- mode: Bluespec; -*-
module way_a_gap_3_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"

  run gapTakeoverCaseTest =
    gapTakenState.then(r2RowsLost).then(handle("r2", "s1", false)).then(handle("r2", "s2", false)).then(publish("B"))
      .then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and SignOnlyAfterLoss and not(bkt.sign) and oneEntryEach and rowLostOnce and bkt.pseq == 7)
  // Fault GA5: the first number alone decides, and s1's gap entry is sent instead of the sign.
  run gapLostStartFaultTest = lostStartState.expect(GapNotForLoss)
  run gapServedCaseTest =
    gapServedState.then(r2RowsLost).then(handle("r2", "s1", false)).then(written("r2", "s2"))
      .then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and logGapsOf("s1") == Set() and logGapsOf("s2").size() == 1 and rowLostOnce and bkt.pseq == 7)
  // Fault look-only-at-start: s1's first list and A end by age before r1 reads them, and the list written again at 3
  // names the first. r1 does not look for it, passes A, and tells s1 nothing.
  run lookOnlyAtStartTest =
    initProfile("tinyLost").then(publish("A")).then(rewrite("s1")).then(tick(MAXAGE)).then(ageLog).then(ageLog)
      .then(r1Again).then(handle("r1", "s1", false))
      .then(if (wire == Set()) unchangedAll else pushAny.then(storeAny))
      .then(handle("r1", "s1", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(finish("r1")).expect(AtLeastOnce)
}
