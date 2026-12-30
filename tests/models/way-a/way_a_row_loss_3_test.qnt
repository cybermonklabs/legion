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
  // The aged starts reach the same ends as the traces whose first steps they stand for.
  run agedOlderRowCaseRowTest = initRowLoss("rowAged").then(takeover("r2")).then(missingRowGap("r2", "s1"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // "rowBegan": the place passed list 4, which lies at or after `began` (2), so the missing row was lost. r2 writes the
  // missing-row gap (2) first, and its copy of 5 names it (3): s1's program reads the gap.
  run beganCaseRowTest = initBegan("rowBegan").then(takeover("r2")).then(missingRowGap("r2", "s1")).then(publish("A"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(2).gapTo > 0 and copyAt(3).prev == 2)
  // Fault written-back-as-new: r2 takes the list written back as new and writes the row at 0 with no gap; its copy of
  // 2 names none, and s1's program, at 0, reads past copy 1 with no notice.
  run writtenBackAsNewFaultRowTest =
    initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
      .then(if (FAULT == "written-back-as-new") writeRow("r2", "s1").then(publish("A"))
        .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")) else noStep)
      .expect(LossTold)
  run firstListEndedCaseRowTest = firstLostEnded.then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny)
    .then(storeAny).then(sessRead("s1")).expect(LossTold and copyAt(3).prev == 2)
  run gapHidesCopyCaseRowTest = gapHidesState
    .expect(NoRepeat and mbox.copies.size() == 3 and nodes.get("r1").pend.get("s1").st == "idle"
      and nodes.get("r1").sc.get("s1") == 3 and nodes.get("r1").key.get("s1").mseq == 2)
}
