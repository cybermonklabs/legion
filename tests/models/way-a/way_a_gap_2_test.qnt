// -*- mode: Bluespec; -*-
module way_a_gap_2_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // A quiet log: r1 has copied u3 and u4 for both and written its place (4) before the 72 hours, so the first number
  // (5) is one above the place, and no entry is written.
  run gapQuietCaseTest =
    gapStart.then(gapMsgs)
      .then(written("r1", "s1")).then(written("r1", "s1")).then(written("r1", "s2")).then(written("r1", "s2"))
      .then(wk("r1")).then(gapDays).then(publish("B")).then(gapOn("r1", "s1")).then(gapOn("r1", "s2")).then(wk("r1"))
      .expect(allHold and mbox.copies.forall(c => c.gapTo == 0) and mbox.last == 6 and bkt.pseq == 7)
  // Fault GA4: the entry leaves the session's mark where it was, so r2's tail read raises s1's number alone, and r2
  // writes s1 a second entry for the same numbers.
  run gapNotInRowFaultTest =
    gapTakenState.then(missingRowGap("r2", "s1")).then(if (FAULT == "gap-not-in-row") written("r2", "s1") else noStep)
      .expect(GapOnce)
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
}
