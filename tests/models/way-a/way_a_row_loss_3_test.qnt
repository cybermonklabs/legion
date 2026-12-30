// -*- mode: Bluespec; -*-
module way_a_row_loss_3_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  run refusedRowKeptCaseRowTest = runningRefused.then(laterCopy).expect(LossTold and copyAt(4).prev == 3)
  // Fault running-owner-tells: the refusal owes the missing-row gap, and r1, the owner that ran all along, writes it.
  run runningOwnerTellsFaultRowTest =
    runningGone.then(if (FAULT == "running-owner-tells") missingRowGap("r1", "s1") else noStep)
      .expect(OnlyNewOwnerTellsRowLost)
  // GapOnce's exception (the search's trace from "rowLoss"): r1 copies 4 (copy 3); a day on, a message comes at 6 and
  // r1 writes s1's row (3), which falls back to 2; s1's program reads copy 3; message 4 and copy 3 end by age; r1's
  // copy of 6 is refused, and r2 takes over. r2 writes the missing-row gap (4), and then a gap entry for 4 (5), as
  // nothing that still stands says that s1 had 4. The loss is told twice, and nothing is lost.
  run agedBeforeSecondGapCaseRowTest = initRowLoss("rowLoss").then(handle("r1", "s1", false)).then(ageLog).then(pushAny)
    .then(storeAny).then(tick(MAXAGE)).then(reconnectAt("r1", CLOCK)).then(ageLog).then(readIds("r1")).then(ageLog)
    .then(publish("A")).then(expireCopy).then(reconnectAt("r2", CLOCK)).then(readList("r1", false))
    .then(writeRow("r1", "s1")).then(rowBack("s1", { num: 2, mlog: 1, mseq: 3, e: 1 })).then(readIds("r2"))
    .then(expireCopy).then(sessRead("s1")).then(ageLog).then(handle("r1", "s1", false)).then(writeM("r1"))
    .then(expireCopy).then(handle("r1", "s1", false)).then(pushAny).then(writeRow("r1", "s1"))
    .then(readList("r2", false)).then(takeover("r2")).then(storeAny).then(writeRow("r1", "s1"))
    .then(missingRowGap("r2", "s1")).then(followTail("r2")).then(handle("r2", "s1", false)).then(pushAny)
    .then(sessRead("s1")).then(storeAny)
    .expect(GapOnce and LossTold and mbox.first == 4 and copyAt(4).gapTo > 0 and copyAt(4).gapLog == 0
      and copyAt(5).gapLog == 1 and copyAt(5).gapTo == 4)
  // "rowBegan": the place passed list 4, which lies at or after `began` (2), so the missing row was lost. r2 writes the
  // missing-row gap (2) first, and its copy of 5 names it (3): s1's program reads the gap.
  run beganCaseRowTest = initBegan("rowBegan").then(takeover("r2")).then(missingRowGap("r2", "s1")).then(publish("A"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(2).gapTo > 0 and copyAt(3).prev == 2)
  // Fault began-by-rests-on: list 4 rests on 1, which lies below `began`, so r2 takes the row as never written; its
  // copy of 5 names none, and s1's program, at 0, reads past copy 1 with no notice.
  run beganByRestsOnFaultRowTest =
    initBegan("rowBegan").then(takeover("r2")).then(publish("A"))
      .then(if (FAULT == "began-by-rests-on") handle("r2", "s1", false).then(pushAny).then(storeAny)
        .then(sessRead("s1")) else noStep)
      .expect(LossTold)
  run firstListEndedCaseRowTest = firstLostEnded.then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny)
    .then(storeAny).then(sessRead("s1")).expect(LossTold and copyAt(3).prev == 2)
}
