// -*- mode: Bluespec; -*-
module way_a_gap_3_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // Fault GA4: the entry leaves the session's mark where it was, so r2's tail read raises s1's number alone, and r2
  // writes s1 a second entry for the same numbers.
  run gapNotInRowFaultTest =
    gapTakenState.then(missingRowGap("r2", "s1")).then(if (FAULT == "gap-not-in-row") written("r2", "s1") else noStep)
      .expect(GapOnce)
  run gapLostStartCaseTest = lostStartState.expect(allHold and SignOnlyAfterLoss and bkt.sign)
  // Fault GA4 there: s1's row keeps the mark that it had (none), and r2 writes s1 a second entry.
  run gapNotInRowFaultSingleTest =
    gapState.then(written("r1", "s1")).then(writeRow("r1", "s1")).then(writeM("r1")).then(r2After)
      .then(missingRowGap("r2", "s1")).then(if (FAULT == "gap-not-in-row") written("r2", "s1") else noStep)
      .expect(GapOnce)
  run gapLostWaitsCaseTest = gapLostState.expect(allHold and bkt.pseq == 2)
  // Fault list-before-place: s1's list is in the log before the slice has a place. That list and A end by age, so the
  // first owner starts above them and knows of no gap.
  run listBeforePlaceTest =
    initProfile("tinyLost").then(publish("A")).then(rewrite("s1")).then(tick(MAXAGE)).then(ageLog).then(ageLog)
      .then(reconnect("r2")).then(readIds("r2")).then(takeover("r2")).expect(AtLeastOnce)
}
