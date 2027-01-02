// -*- mode: Bluespec; -*-
module way_a_row_loss_5_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // Fault older-row-no-age-check: no gap; r2's copy of 4 is refused, r2 reads its own copy 1, which has ended, and
  // writes again naming 1: s1's program, at 1, reads past copy 2 with no notice.
  run olderRowNoAgeCheckFaultRowTest =
    olderRowGone
      .then(if (FAULT == "older-row-no-age-check") handle("r2", "s1", false).then(pushAny).then(storeAny)
        .then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny).then(storeAny).then(sessRead("s1")) else noStep)
      .expect(LossTold)
  // The same branch 71 hours after the stores: the row falls back to 1, and copies 1 and 2 end while the log still has
  // every entry.
  action rowAt71Hours: bool = initRowLoss("rowLoss71").then(sessRead("s1")).then(rowBack("s1", K1)).then(takeover("r2"))
    .then(expireCopy).then(expireCopy)
  // List 1 is 71 hours old, so r2 writes the missing-row gap first (3), and its copy of 4 names it (4).
  run olderRowAt71CaseRowTest = rowAt71Hours.then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
    .then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(3).gapTo > 0 and copyAt(4).prev == 3 and ses.get("s1").place == 4)
  // Fault older-row-at-72: no gap; r2's copy of 4 is refused, r2 reads its own copy 1, which has ended, and writes
  // again naming 1: s1's program, at 1, reads past copy 2 with no notice.
  run olderRowAt72FaultRowTest =
    rowAt71Hours
      .then(if (FAULT == "older-row-at-72") handle("r2", "s1", false).then(pushAny).then(storeAny)
        .then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny).then(storeAny).then(sessRead("s1")) else noStep)
      .expect(LossTold)
  // A list written again after the takeover (6), and r2's first write only after the copies have ended: list 1 no
  // longer stands, so r2 writes the missing-row gap first, and s1's program reads it.
  run lateReadRowCaseRowTest = initRowLoss("rowRenew").then(sessRead("s1")).then(rowBack("s1", K1)).then(takeover("r2"))
    .then(rewrite("s1")).then(tick(MAXAGE)).then(reconnect("r2")).then(readIds("r2"))
    .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(expireCopy).then(expireCopy)
    .then(missingRowGap("r2", "s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(4).gapTo > 0 and ses.get("s1").place == 4)
  // The same order at 71 hours, while the log still has every entry: list 1 is that old, so the gap comes first too.
  run lateReadRowAt71CaseRowTest = initRowLoss("rowRenew").then(sessRead("s1")).then(rowBack("s1", K1))
    .then(takeover("r2")).then(rewrite("s1")).then(tick(MAXAGE - 2 * HOUR))
    .then(expireCopy).then(expireCopy).then(expireCopy).then(missingRowGap("r2", "s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(4).gapTo > 0 and ses.get("s1").place == 4)
  run firstListCaseRowTest = firstLostTakeover.then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
    .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .expect(ChainIntact and NoRepeat and mbox.copies.size() == 3 and copyAt(3).prev == 2)
  // Fault row-lost-keeps-mark: the gap leaves r2's mark below A, and r2 copies A again.
  run rowLostKeepsMarkGoneFaultRowTest =
    goneWhileSent.then(if (FAULT == "row-lost-keeps-mark") pushAny.then(storeAny) else noStep).expect(NoRepeat)
  run rowLostKeepsMarkAgedFaultRowTest =
    agedWhileSent.then(if (FAULT == "row-lost-keeps-mark") pushAny.then(storeAny) else noStep).expect(NoRepeat)
  run gapKeepsCopyFloorCaseRowTest = refusedOnGap
    .expect(NoRepeat and mbox.copies.size() == 2 and nodes.get("r1").pend.get("s1").st == "idle")
}
