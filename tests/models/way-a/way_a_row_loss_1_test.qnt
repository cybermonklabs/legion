// -*- mode: Bluespec; -*-
module way_a_row_loss_1_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // r2 writes the missing-row gap at 3 and then the copy of 4 at 4, which names the gap; s1's program, at 0, reads
  // the gap first.
  run goneRowCaseRowTest = goneTakeover.then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and ses.get("s1").place == 4 and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // Fault zero-row-no-gap: no gap; the copy of 4 names no copy before it, as none stands, and s1's program, at 0,
  // reads past copies 1 and 2 with no notice.
  run zeroRowNoGapFaultRowTest =
    goneTakeover
      .then(if (FAULT == "zero-row-no-gap") handle("r2", "s1", false).then(pushAny).then(storeAny)
        .then(sessRead("s1")) else noStep)
      .expect(LossTold)
  run runningZeroCaseRowTest = runningZero.then(writeRow("r1", "s1"))
    .expect(NoRepeat and nodes.get("r1").owe == Set() and mbox.copies.forall(c => c.gapTo == 0)
      and bkt.keys.get("s1") == nodes.get("r1").key.get("s1") and bkt.keys.get("s1").e == 1)
  run renewedRowCaseRowTest = renewedRow.then(renewedLater)
    .expect(LossTold and bkt.keys.get("s1").e == 5 and copyAt(4).prev == 3)
  // Fault began-by-rests-on: list 4 rests on 1, which lies below `began`, so r2 takes the row as never written; its
  // copy of 5 names none, and s1's program, at 0, reads past copy 1 with no notice.
  run beganByRestsOnFaultRowTest =
    initBegan("rowBegan").then(takeover("r2")).then(publish("A"))
      .then(if (FAULT == "began-by-rests-on") handle("r2", "s1", false).then(pushAny).then(storeAny)
        .then(sessRead("s1")) else noStep)
      .expect(LossTold)
  // "rowRestored": s1's list carries first_write, so it is not new; no list of s1 lies at or below the place, and
  // `began` names the log's earlier identity: the missing row was lost. r2 writes the gap (2) before the row and the
  // copy of 2 (3), and s1's program reads the gap.
  run restoredCaseRowTest = initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(missingRowGap("r2", "s1")).then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false))
    .then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(2).gapTo > 0 and copyAt(3).prev == 2)
  run rowLostGoneCaseRowTest = goneWhileSent
    .expect(NoRepeat and mbox.copies.size() == 2 and copyAt(2).gapTo > 0 and copyAt(2).prev == 1
      and nodes.get("r2").pend.get("s1").st == "idle" and nodes.get("r2").sc.get("s1") == 3)
}
