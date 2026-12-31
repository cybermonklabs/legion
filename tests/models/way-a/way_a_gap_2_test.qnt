// -*- mode: Bluespec; -*-
module way_a_gap_2_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  run gapBesideCopyCaseSingleTest =
    besideCopy.expect(ChainIntact and copiesOf("s2").exists(c => c.gapTo > 0 and c.prev == 2 and not(c.alone)))
  run gapTakeoverCaseTest =
    gapTakenState.then(r2RowsLost).then(handle("r2", "s1", false)).then(handle("r2", "s2", false)).then(publish("B"))
      .then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and SignOnlyAfterLoss and not(bkt.sign) and oneEntryEach and rowLostOnce and bkt.pseq == 7)
  // Fault GA1: each entry names number 4 as a copy names its message, with its store time. The look reads the log at
  // 4, finds no message there and a time under 71 hours, and raises a sign with no loss.
  run gapNamesMessageFaultTest = gapTakenState.expect(SignOnlyAfterLoss)
  run gapServedCaseTest =
    gapServedState.then(r2RowsLost).then(handle("r2", "s1", false)).then(written("r2", "s2"))
      .then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and logGapsOf("s1") == Set() and logGapsOf("s2").size() == 1 and rowLostOnce and bkt.pseq == 7)
  // Fault GA2: r1 sends both entries and moves each session's place past the gap at once; it writes its place (4)
  // and stops before the entries are stored. r2 starts at 5: no entry for the log's gap is ever written (s1's
  // missing-row gap names no log number), and u7's copy for s1 comes with nothing before it.
  run gapPlaceFirstFaultTest =
    gapState.then(handle("r1", "s1", false)).then(handle("r1", "s2", false)).then(wk("r1")).then(r2After)
      .then(publish("B")).then(missingRowGap("r2", "s1"))
      .then(if (FAULT == "gap-place-first") gapOn("r2", "s1") else noStep)
      .expect(GapEntryFirst)
}
