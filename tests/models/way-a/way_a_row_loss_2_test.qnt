// -*- mode: Bluespec; -*-
module way_a_row_loss_2_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // Fault adopt-older-row: r1 takes the older row (1), and its copy of 6 names 1: s1's program, at 1, reads past
  // copies 2 and 3 with no notice.
  run adoptOlderRowFaultRowTest = runningRefused.then(laterCopy).expect(LossTold)
  run olderRowCaseRowTest = olderRowGone.then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // A list written again after the takeover (6), and r2's first write only after the copies have ended: list 1 no
  // longer stands, so r2 writes the missing-row gap first, and s1's program reads it.
  run lateReadRowCaseRowTest = initRowLoss("rowRenew").then(sessRead("s1")).then(rowBack("s1", K1)).then(takeover("r2"))
    .then(rewrite("s1")).then(tick(MAXAGE)).then(reconnect("r2")).then(readIds("r2"))
    .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(expireCopy).then(expireCopy)
    .then(missingRowGap("r2", "s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(4).gapTo > 0 and ses.get("s1").place == 4)
  // "rowRestoredNew": the log and the bucket both came back new; r2 starts below s1's list written back at 1, and
  // `began` names the log's present identity. The list is not new (first_write, and copies stand), but nothing was
  // passed under this bucket: no gap, and s1's first row takes the mailbox's newest number (2).
  run restoredNewCaseRowTest = initBegan("rowRestoredNew").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(sessRead("s1")).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and bkt.began == (2, 0) and mbox.copies.forall(c => c.gapTo == 0) and bkt.keys.get("s1").num == 2
      and copyAt(3).prev == 2)
  // Fault adopt-older-row: r1 takes the older row (1), and its copy of 6 names 1: s1's program, at 1, reads past
  // copies 2 and 3 with no notice.
  run agedPubAdoptFaultRowTest = agedPubCopy.expect(LossTold)
  run rowLostAgedCaseRowTest = agedWhileSent
    .expect(NoRepeat and mbox.copies.size() == 4 and copyAt(4).gapTo > 0 and copyAt(4).prev == 3
      and nodes.get("r2").pend.get("s1").st == "idle" and nodes.get("r2").sc.get("s1") == 5)
  // Fault gap-hides-copy: the tail read and the gap take the mark from the newest entry alone, and r1 copies A again.
  run gapHidesCopyFaultRowTest =
    gapHidesState.then(if (FAULT == "gap-hides-copy") pushAny.then(storeAny) else noStep).expect(NoRepeat)
}
