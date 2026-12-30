module gap_once_5c_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // The exception's trace up to where r1 writes s1's row, which falls back to 2, and s1's program reads copy 3.
  action readCopy: bool = initRowLoss("rowLoss").then(handle("r1", "s1", false)).then(ageLog).then(pushAny)
    .then(storeAny).then(tick(MAXAGE)).then(reconnectAt("r1", CLOCK)).then(ageLog).then(readIds("r1")).then(ageLog)
    .then(publish("A")).then(expireCopy).then(reconnectAt("r2", CLOCK)).then(readList("r1", false))
    .then(writeRow("r1", "s1")).then(rowBack("s1", { num: 2, mlog: 1, mseq: 3, e: 1 })).then(readIds("r2"))
    .then(expireCopy).then(sessRead("s1")).then(ageLog)
  action takes: bool = readList("r2", false).then(takeover("r2")).then(missingRowGap("r2", "s1")).then(followTail("r2"))
    .then(handle("r2", "s1", false))
  action stores: bool = if (wire == Set()) unchangedAll else pushAny.then(storeAny)
  action withMbox(f: int, cs: Set[Copy]): bool = all {
    mbox' = { ...mbox, first: f, copies: cs }, env' = env, log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action end: bool = readCopy.then(handle("r1", "s1", false)).then(writeM("r1"))
    .then(expireCopy).then(handle("r1", "s1", false)).then(pushAny).then(writeRow("r1", "s1"))
    .then(readList("r2", false)).then(takeover("r2")).then(storeAny).then(writeRow("r1", "s1"))
    .then(missingRowGap("r2", "s1")).then(followTail("r2")).then(handle("r2", "s1", false)).then(pushAny)
    .then(sessRead("s1")).then(storeAny)
  def swap(c: Copy, d: Copy): Set[Copy] = mbox.copies.exclude(Set(c)).union(Set(d))
  val shape: bool = copyAt(3).seq == 4 and copyAt(4).gapLog == 0 and copyAt(4).gapTo > 0 and copyAt(5).gapLog == 1 and copyAt(5).gapTo == 4

  run allowedEndedAndGapBetweenTest = end.expect(shape and mbox.first == 4 and GapOnce)
  run brokenCopyStandsTest = end.then(withMbox(3, mbox.copies)).expect(shape and not(GapOnce))
  run brokenNoGapBetweenTest = end.then(withMbox(mbox.first, mbox.copies.exclude(Set(copyAt(4))))).expect(not(GapOnce))
  run brokenGapOfOtherSessionTest = end.then(withMbox(mbox.first, swap(copyAt(4), { ...copyAt(4), sess: "s2" }))).expect(not(GapOnce))
  run brokenGapBeforeCopyTest =
    end.then(withMbox(mbox.first, swap(copyAt(4), { ...copyAt(4), at: 2 }).exclude(Set(copyAt(2))))).expect(not(GapOnce))
  run brokenGapThatNamesTheLogTest = end.then(withMbox(mbox.first, swap(copyAt(4), { ...copyAt(4), gapLog: 1, gapTo: 3 }))).expect(not(GapOnce))
  run seenOnlyBeforeTheCopyEndsTest = end.then(withMbox(3, mbox.copies)).expect(not(GapOnce))
    .then(withMbox(4, mbox.copies)).expect(GapOnce)
  // By steps: on the form no second gap is written while copy 3 stands; on a fault's copy it is, and the property breaks.
  run secondGapWhileCopyStandsTest = readCopy.then(takes).then(stores).expect(GapOnce)
  run secondGapWhileCopyStandsShapeTest = readCopy.then(takes).then(stores)
    .expect(mbox.first == 3 and copyAt(3).seq == 4 and copyAt(4).gapLog == 0 and copyAt(4).gapTo > 0
      and (if (FAULT == "none") mbox.last == 4 else shape))
}
