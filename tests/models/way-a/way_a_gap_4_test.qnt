// -*- mode: Bluespec; -*-
module way_a_gap_4_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"

  // One owner: r1 writes each session one entry (s1's at number 1, s2's at 2), which names no message and holds 4 as
  // the last number that ended unread and 3 as the first that the session missed. Then it passes the lists, copies
  // u7 for both, and its place reaches 7.
  run gapEntriesCaseTest =
    gapState.then(written("r1", "s1")).then(written("r1", "s2")).then(publish("B"))
      .then(gapOn("r1", "s1")).then(gapOn("r1", "s2")).then(wk("r1"))
      .expect(allHold and oneEntryEach and bkt.pseq == 7
        and copyAt(1).logId == 0 and copyAt(1).gapTo == 4 and copyAt(1).gapFrom == 3)
  // Fault GA5: the first number alone decides, and s1's gap entry is sent instead of the sign.
  run gapLostStartFaultTest = lostStartState.expect(GapNotForLoss)
  // A stop after one entry: r1 has stored s1's entry and stops. r2 writes each session's missing-row gap; its tail
  // read raises s1's mark to 4; r2 passes the gap for s1 and writes s2's entry.
  run gapStopCaseTest =
    gapState.then(written("r1", "s1")).then(r2After).then(r2RowsLost).then(handle("r2", "s1", false))
      .then(written("r2", "s2")).then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and oneEntryEach and rowLostOnce and bkt.pseq == 7)
  run gapLostAnswerCaseTest =
    gapLostState.then(resolve("r1", "s2")).then(wk("r1")).expect(allHold and oneEntryEach and bkt.pseq == 4)
  // Fault look-only-at-start: s1's first list and A end by age before r1 reads them, and the list written again at 3
  // names the first. r1 does not look for it, passes A, and tells s1 nothing.
  run lookOnlyAtStartTest =
    initProfile("tinyLost").then(publish("A")).then(rewrite("s1")).then(tick(MAXAGE)).then(ageLog).then(ageLog)
      .then(r1Again).then(handle("r1", "s1", false))
      .then(if (wire == Set()) unchangedAll else pushAny.then(storeAny))
      .then(handle("r1", "s1", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(finish("r1")).expect(AtLeastOnce)
}
