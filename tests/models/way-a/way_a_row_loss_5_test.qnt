// -*- mode: Bluespec; -*-
module way_a_row_loss_5_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  run agedGoneRowCaseRowTest = initRowLoss("rowAgedZero").then(takeover("r2")).then(missingRowGap("r2", "s1"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and ses.get("s1").place == 4 and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // Fault copied-judged-before-b: r2 judges A by its key before B, and copies it again on 1, the raised number.
  run copiedJudgedBeforeBFaultRowTest =
    copyLandsAfterTakeover.then(handle("r2", "s1", false))
      .then(if (FAULT == "copied-judged-before-b") pushAny.then(storeAny) else noStep)
      .expect(NoRepeat)
  // "rowBeganLost": r2 starts at 3, which `began` names; the newest list at or below it, 1, lies below, so the missing
  // row was not lost: rule B raises s1's number to the mailbox's newest (2), and r2's copy of 4 names it.
  run beganLostCaseRowTest = initBegan("rowBeganLost").then(takeover("r2")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and bkt.began == (1, 3) and mbox.copies.forall(c => c.gapTo == 0) and copyAt(3).prev == 2)
  run agedPubRefusedCaseRowTest = agedPubCopy.expect(LossTold and copyAt(4).prev == 3)
  // Fault row-lost-keeps-mark: the gap leaves r2's mark below A, and r2 copies A again.
  run rowLostKeepsMarkGoneFaultRowTest =
    goneWhileSent.then(if (FAULT == "row-lost-keeps-mark") pushAny.then(storeAny) else noStep).expect(NoRepeat)
  run rowLostKeepsMarkAgedFaultRowTest =
    agedWhileSent.then(if (FAULT == "row-lost-keeps-mark") pushAny.then(storeAny) else noStep).expect(NoRepeat)
}
