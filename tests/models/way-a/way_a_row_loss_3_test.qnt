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
  // Fault older-row-no-age-check: no gap; r2's copy of 4 is refused, r2 reads its own copy 1, which has ended, and
  // writes again naming 1: s1's program, at 1, reads past copy 2 with no notice.
  run olderRowNoAgeCheckFaultRowTest =
    olderRowGone
      .then(if (FAULT == "older-row-no-age-check") handle("r2", "s1", false).then(pushAny).then(storeAny)
        .then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny).then(storeAny).then(sessRead("s1")) else noStep)
      .expect(LossTold)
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
  // r2's first write is for A: rule B raises its number to 1 with A's mark, so r2 passes A, and its row names 1.
  run judgedAfterBCaseRowTest = copyLandsAfterTakeover.then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
    .expect(NoRepeat and mbox.copies.size() == 1 and bkt.keys.get("s1").num == 1
      and not(nodes.get("r2").cmp.contains("s1")))
  // Fault written-back-as-new: r2 takes the list written back as new and writes the row at 0 with no gap; its copy of
  // 2 names none, and s1's program, at 0, reads past copy 1 with no notice.
  run writtenBackAsNewFaultRowTest =
    initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
      .then(if (FAULT == "written-back-as-new") writeRow("r2", "s1").then(publish("A"))
        .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")) else noStep)
      .expect(LossTold)
  run firstListCaseRowTest = firstLostTakeover.then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
    .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .expect(ChainIntact and NoRepeat and mbox.copies.size() == 3 and copyAt(3).prev == 2)
  run takeoverReadCaseRowTest = lostAfterTakeover.then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
    .expect(NoRepeat and mbox.copies.size() == 1
      and not(nodes.get("r2").owe.contains("s1")) and not(nodes.get("r2").cmp.contains("s1"))
      and nodes.get("r2").role == "standby" and bkt.keys.get("s1") == ZERO)
}
