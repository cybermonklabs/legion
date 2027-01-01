// -*- mode: Bluespec; -*-
module way_a_row_loss_7_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  run olderRowCaseRowTest = olderRowGone.then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and OnlyNewOwnerTellsRowLost and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // Fault copied-judged-before-b: r2 judges A by its key before B, and copies it again on 1, the raised number.
  run copiedJudgedBeforeBFaultRowTest =
    copyLandsAfterTakeover.then(handle("r2", "s1", false))
      .then(if (FAULT == "copied-judged-before-b") pushAny.then(storeAny) else noStep)
      .expect(NoRepeat)
  // "rowBegan": the place passed list 4, which lies at or after `began` (2), so the missing row was lost. r2 writes the
  // missing-row gap (2) first, and its copy of 5 names it (3): s1's program reads the gap.
  run beganCaseRowTest = initBegan("rowBegan").then(takeover("r2")).then(missingRowGap("r2", "s1")).then(publish("A"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(2).gapTo > 0 and copyAt(3).prev == 2)
  run agedPubRefusedCaseRowTest = agedPubCopy.expect(LossTold and copyAt(4).prev == 3)
  // Fault gap-loses-copy-floor: the refusal takes the mark from the gap alone, and r1 copies A again.
  run gapLosesCopyFloorFaultRowTest =
    refusedOnGap.then(if (FAULT == "gap-loses-copy-floor") pushAny.then(storeAny) else noStep).expect(NoRepeat)
}
