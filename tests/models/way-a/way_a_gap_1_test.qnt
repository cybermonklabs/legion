// -*- mode: Bluespec; -*-
module way_a_gap_1_test {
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
  // Fault GA1: each entry names number 4 as a copy names its message, with its store time. The look reads the log at
  // 4, finds no message there and a time under 71 hours, and raises a sign with no loss.
  run gapNamesMessageFaultTest = gapTakenState.expect(SignOnlyAfterLoss)
  // A stop after one entry: r1 has stored s1's entry and stops. r2 writes each session's missing-row gap; its tail
  // read raises s1's mark to 4; r2 passes the gap for s1 and writes s2's entry.
  run gapStopCaseTest =
    gapState.then(written("r1", "s1")).then(r2After).then(r2RowsLost).then(handle("r2", "s1", false))
      .then(written("r2", "s2")).then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and oneEntryEach and rowLostOnce and bkt.pseq == 7)
  // Fault GA2: r1 sends both entries and moves each session's place past the gap at once; it writes its place (4)
  // and stops before the entries are stored. r2 starts at 5: no entry for the log's gap is ever written (s1's
  // missing-row gap names no log number), and u7's copy for s1 comes with nothing before it.
  run gapPlaceFirstFaultTest =
    gapState.then(handle("r1", "s1", false)).then(handle("r1", "s2", false)).then(wk("r1")).then(r2After)
      .then(publish("B")).then(missingRowGap("r2", "s1"))
      .then(if (FAULT == "gap-place-first") gapOn("r2", "s1") else noStep)
      .expect(GapEntryFirst)
  run gapLostAnswerCaseTest =
    gapLostState.then(resolve("r1", "s2")).then(wk("r1")).expect(allHold and oneEntryEach and bkt.pseq == 4)
}
