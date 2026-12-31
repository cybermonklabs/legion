// -*- mode: Bluespec; -*-
module way_a_row_loss_2_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"

  run refusedRowKeptCaseRowTest = runningRefused.then(laterCopy).expect(LossTold and copyAt(4).prev == 3)
  // Fault adopt-older-row: r1 takes the older row (1), and its copy of 6 names 1: s1's program, at 1, reads past
  // copies 2 and 3 with no notice.
  run adoptOlderRowFaultRowTest = runningRefused.then(laterCopy).expect(LossTold)
  // The aged starts reach the same ends as the traces whose first steps they stand for.
  run agedOlderRowCaseRowTest = initRowLoss("rowAged").then(takeover("r2")).then(missingRowGap("r2", "s1"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // "rowRestored": s1's list carries first_write, so it is not new; no list of s1 lies at or below the place, and
  // `began` names the log's earlier identity: the missing row was lost. r2 writes the gap (2) before the row and the
  // copy of 2 (3), and s1's program reads the gap.
  run restoredCaseRowTest = initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(missingRowGap("r2", "s1")).then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false))
    .then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(2).gapTo > 0 and copyAt(3).prev == 2)
  // Fault adopt-older-row: r1 takes the older row (1), and its copy of 6 names 1: s1's program, at 1, reads past
  // copies 2 and 3 with no notice.
  run agedPubAdoptFaultRowTest = agedPubCopy.expect(LossTold)
  run rowLostAgedCaseRowTest = agedWhileSent
    .expect(NoRepeat and mbox.copies.size() == 4 and copyAt(4).gapTo > 0 and copyAt(4).prev == 3
      and nodes.get("r2").pend.get("s1").st == "idle" and nodes.get("r2").sc.get("s1") == 5)
}
