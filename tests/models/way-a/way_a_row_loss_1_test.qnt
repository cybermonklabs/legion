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
  // The same order on the form: r1 keeps the row to be written, and CleanRowStands holds.
  run runningZeroRefusedCaseRowTest = runningZero.expect(CleanRowStands and nodes.get("r1").dirty.contains("s1"))
  // A list written again after the takeover (6), and r2's first write only after the copies have ended: list 1 no
  // longer stands, so r2 writes the missing-row gap first, and s1's program reads it.
  run lateReadRowCaseRowTest = initRowLoss("rowRenew").then(sessRead("s1")).then(rowBack("s1", K1)).then(takeover("r2"))
    .then(rewrite("s1")).then(tick(MAXAGE)).then(reconnect("r2")).then(readIds("r2"))
    .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(expireCopy).then(expireCopy)
    .then(missingRowGap("r2", "s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(4).gapTo > 0 and ses.get("s1").place == 4)
  // Fault copied-judged-before-b: r2 judges A by its key before B, and copies it again on 1, the raised number.
  run copiedJudgedBeforeBFaultRowTest =
    copyLandsAfterTakeover.then(handle("r2", "s1", false))
      .then(if (FAULT == "copied-judged-before-b") pushAny.then(storeAny) else noStep)
      .expect(NoRepeat)
  // "rowRestoredNew": the log and the bucket both came back new; r2 starts below s1's list written back at 1, and
  // `began` names the log's present identity. The list is not new (first_write, and copies stand), but nothing was
  // passed under this bucket: no gap, and s1's first row takes the mailbox's newest number (2).
  run restoredNewCaseRowTest = initBegan("rowRestoredNew").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(sessRead("s1")).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and bkt.began == (2, 0) and mbox.copies.forall(c => c.gapTo == 0) and bkt.keys.get("s1").num == 2
      and copyAt(3).prev == 2)
  run takeoverReadCaseRowTest = lostAfterTakeover.then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
    .expect(NoRepeat and mbox.copies.size() == 1
      and not(nodes.get("r2").owe.contains("s1")) and not(nodes.get("r2").cmp.contains("s1"))
      and nodes.get("r2").role == "standby" and bkt.keys.get("s1") == ZERO)
}
