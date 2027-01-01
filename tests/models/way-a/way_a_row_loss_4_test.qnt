// -*- mode: Bluespec; -*-
module way_a_row_loss_4_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  run runningZeroCaseRowTest = runningZero.then(writeRow("r1", "s1"))
    .expect(NoRepeat and RowTakenNamesOwnList and CleanRowStands and nodes.get("r1").owe == Set()
      and mbox.copies.forall(c => c.gapTo == 0)
      and bkt.keys.get("s1") == nodes.get("r1").key.get("s1") and bkt.keys.get("s1").e == 1)
  // Fault refusal-clears-by-number: the stored number (0) has reached r1's own, so r1 takes the row as written, and
  // the bucket keeps a row that names no list entry while r1's names list 1. r1 has read the key's revision.
  run refusalClearsFaultRowTest = runningZero.expect(RowTakenNamesOwnList)
  run renewedRowCaseRowTest = renewedRow.then(renewedLater)
    .expect(LossTold and bkt.keys.get("s1").e == 5 and copyAt(4).prev == 3)
  // The row renewed before copies 1 to 3 end at 71 hours: r2's copy of 6 is refused, r2 reads its own copy 3, which has
  // ended, and writes again naming 3.
  run renewedRowAt71CaseRowTest = renewedRow.then(tick(MAXAGE - 2 * HOUR)).then(expireCopy).then(expireCopy)
    .then(expireCopy).then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny).then(storeAny).then(sessRead("s1"))
    .expect(LossTold and copyAt(4).prev == 3 and log.first == 1)
  // "rowRestoredNew": the log and the bucket both came back new; r2 starts below s1's list written back at 1, and
  // `began` names the log's present identity. The list is not new (first_write, and copies stand), but nothing was
  // passed under this bucket: no gap, and s1's first row takes the mailbox's newest number (2).
  run restoredNewCaseRowTest = initBegan("rowRestoredNew").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(sessRead("s1")).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and bkt.began == (2, 0) and mbox.copies.forall(c => c.gapTo == 0) and bkt.keys.get("s1").num == 2
      and copyAt(3).prev == 2)
  // Fault first-list-starts-at-zero: at list 1, r2 starts s1's row at 0 and reads no mailbox, and writes the row on 0.
  // Its copy of C goes on 0 at once and names 0: s1's program, at 0, reads past copies 1 and 2 with no notice.
  run firstListAtZeroFaultRowTest =
    firstLostEnded.then(if (FAULT == "first-list-starts-at-zero") sessRead("s1") else noStep).expect(LossTold)
  run gapHidesCopyCaseRowTest = gapHidesState
    .expect(NoRepeat and mbox.copies.size() == 3 and nodes.get("r1").pend.get("s1").st == "idle"
      and nodes.get("r1").sc.get("s1") == 3 and nodes.get("r1").key.get("s1").mseq == 2)
}
