// -*- mode: Bluespec; -*-
module way_a_gap_1_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  run gapNamesNoneFaultSingleTest = besideCopy.expect(ChainIntact)
  // A quiet log: r1 has copied u3 and u4 for both and written its place (4) before the 72 hours, so the first number
  // (5) is one above the place, and no entry is written.
  run gapQuietCaseTest =
    gapStart.then(gapMsgs)
      .then(written("r1", "s1")).then(written("r1", "s1")).then(written("r1", "s2")).then(written("r1", "s2"))
      .then(wk("r1")).then(gapDays).then(publish("B")).then(gapOn("r1", "s1")).then(gapOn("r1", "s2")).then(wk("r1"))
      .expect(allHold and mbox.copies.forall(c => c.gapTo == 0) and mbox.last == 6 and bkt.pseq == 7)
  // The same stop after s1's row and m (single writes): m (1) covers s1's entry, so r2's tail read finds nothing, and
  // r2 passes the gap for s1 by its row, which names 4.
  run gapStopAfterRowCaseSingleTest =
    gapState.then(written("r1", "s1")).then(writeRow("r1", "s1")).then(writeM("r1")).then(r2After).then(r2RowsLost)
      .then(handle("r2", "s1", false)).then(written("r2", "s2"))
      .then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and oneEntryEach and rowLostOnce and bkt.pseq == 7)
  // Fault GA3: r2 writes s1 an entry over its row, which has reached 4: a session served past the numbers is told.
  run gapServedAgainFaultTest =
    gapServedState.then(missingRowGap("r2", "s1")).then(if (FAULT == "gap-all-again") written("r2", "s1") else noStep)
      .expect(GapOnce)
  // Fault gap-all-again: s1's program has read copy 3, s1's row has fallen back to 2, and message 4 has ended by age. r2
  // takes over and writes the missing-row gap (4), and then a gap for number 4 (5) while copy 3 still stands. Once that
  // copy ends too, the property holds again, so the run ends right after the store.
  run secondGapWhileCopyStandsTest =
    initRowLoss("rowLoss").then(handle("r1", "s1", false)).then(ageLog).then(pushAny).then(storeAny).then(tick(MAXAGE))
      .then(reconnectAt("r1", CLOCK)).then(ageLog).then(readIds("r1")).then(ageLog).then(publish("A")).then(expireCopy)
      .then(reconnectAt("r2", CLOCK)).then(readList("r1", false)).then(writeRow("r1", "s1"))
      .then(rowBack("s1", { num: 2, mlog: 1, mseq: 3, e: 1 })).then(readIds("r2")).then(expireCopy).then(sessRead("s1"))
      .then(ageLog).then(readList("r2", false)).then(takeover("r2")).then(missingRowGap("r2", "s1"))
      .then(followTail("r2")).then(handle("r2", "s1", false))
      .then(if (wire == Set()) unchangedAll else pushAny.then(storeAny)).expect(GapOnce)
}
