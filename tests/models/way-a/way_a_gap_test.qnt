// -*- mode: Bluespec; -*-
module way_a_gap_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }

  // One owner: r1 writes each session one entry (s1's at number 1, s2's at 2), which names no message and holds 4 as
  // the last number that ended unread and 3 as the first that the session missed. Then it passes the lists, copies
  // u7 for both, and its place reaches 7.
  run gapEntriesCaseTest =
    gapState.then(written("r1", "s1")).then(written("r1", "s2")).then(publish("B"))
      .then(gapOn("r1", "s1")).then(gapOn("r1", "s2")).then(wk("r1"))
      .expect(allHold and oneEntryEach and bkt.pseq == 7
        and copyAt(1).logId == 0 and copyAt(1).gapTo == 4 and copyAt(1).gapFrom == 3)
  // A quiet log: r1 has copied u3 and u4 for both and written its place (4) before the 72 hours, so the first number
  // (5) is one above the place, and no entry is written.
  run gapQuietCaseTest =
    gapStart.then(gapMsgs)
      .then(written("r1", "s1")).then(written("r1", "s1")).then(written("r1", "s2")).then(written("r1", "s2"))
      .then(wk("r1")).then(gapDays).then(publish("B")).then(gapOn("r1", "s1")).then(gapOn("r1", "s2")).then(wk("r1"))
      .expect(allHold and mbox.copies.forall(c => c.gapTo == 0) and mbox.last == 6 and bkt.pseq == 7)
  run gapTakeoverCaseTest =
    gapTakenState.then(r2RowsLost).then(handle("r2", "s1", false)).then(handle("r2", "s2", false)).then(publish("B"))
      .then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and SignOnlyAfterLoss and not(bkt.sign) and oneEntryEach and rowLostOnce and bkt.pseq == 7)
  // Fault GA1: each entry names number 4 as a copy names its message, with its store time. The look reads the log at
  // 4, finds no message there and a time under 71 hours, and raises a sign with no loss.
  run gapNamesMessageFaultTest = gapTakenState.expect(SignOnlyAfterLoss)
  // Fault GA4: the entry leaves the session's mark where it was, so r2's tail read raises s1's number alone, and r2
  // writes s1 a second entry for the same numbers.
  run gapNotInRowFaultTest =
    gapTakenState.then(missingRowGap("r2", "s1")).then(if (FAULT == "gap-not-in-row") written("r2", "s1") else noStep)
      .expect(GapOnce)
  run gapLostStartCaseTest = lostStartState.expect(allHold and SignOnlyAfterLoss and bkt.sign)
  // Fault GA5: the first number alone decides, and s1's gap entry is sent instead of the sign.
  run gapLostStartFaultTest = lostStartState.expect(GapNotForLoss)
  // A stop after one entry: r1 has stored s1's entry and stops. r2 writes each session's missing-row gap; its tail
  // read raises s1's mark to 4; r2 passes the gap for s1 and writes s2's entry.
  run gapStopCaseTest =
    gapState.then(written("r1", "s1")).then(r2After).then(r2RowsLost).then(handle("r2", "s1", false))
      .then(written("r2", "s2")).then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and oneEntryEach and rowLostOnce and bkt.pseq == 7)
  // The same stop after s1's row and m (single writes): m (1) covers s1's entry, so r2's tail read finds nothing, and
  // r2 passes the gap for s1 by its row, which names 4.
  run gapStopAfterRowCaseSingleTest =
    gapState.then(written("r1", "s1")).then(writeRow("r1", "s1")).then(writeM("r1")).then(r2After).then(r2RowsLost)
      .then(handle("r2", "s1", false)).then(written("r2", "s2"))
      .then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and oneEntryEach and rowLostOnce and bkt.pseq == 7)
  // Fault GA4 there: s1's row keeps the mark that it had (none), and r2 writes s1 a second entry.
  run gapNotInRowFaultSingleTest =
    gapState.then(written("r1", "s1")).then(writeRow("r1", "s1")).then(writeM("r1")).then(r2After)
      .then(missingRowGap("r2", "s1")).then(if (FAULT == "gap-not-in-row") written("r2", "s1") else noStep)
      .expect(GapOnce)
  run gapServedCaseTest =
    gapServedState.then(r2RowsLost).then(handle("r2", "s1", false)).then(written("r2", "s2"))
      .then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and logGapsOf("s1") == Set() and logGapsOf("s2").size() == 1 and rowLostOnce and bkt.pseq == 7)
  // Fault GA3: r2 writes s1 an entry over its row, which has reached 4: a session served past the numbers is told.
  run gapServedAgainFaultTest =
    gapServedState.then(missingRowGap("r2", "s1")).then(if (FAULT == "gap-all-again") written("r2", "s1") else noStep)
      .expect(GapOnce)
  // Fault GA2: r1 sends both entries and moves each session's place past the gap at once; it writes its place (4)
  // and stops before the entries are stored. r2 starts at 5: no entry for the log's gap is ever written (s1's
  // missing-row gap names no log number), and u7's copy for s1 comes with nothing before it.
  run gapPlaceFirstFaultTest =
    gapState.then(handle("r1", "s1", false)).then(handle("r1", "s2", false)).then(wk("r1")).then(r2After)
      .then(publish("B")).then(missingRowGap("r2", "s1"))
      .then(if (FAULT == "gap-place-first") gapOn("r2", "s1") else noStep)
      .expect(GapEntryFirst)
  run gapLostWaitsCaseTest = gapLostState.expect(allHold and bkt.pseq == 2)
  run gapLostAnswerCaseTest =
    gapLostState.then(resolve("r1", "s2")).then(wk("r1")).expect(allHold and oneEntryEach and bkt.pseq == 4)
}
