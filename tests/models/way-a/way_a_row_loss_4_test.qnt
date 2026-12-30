// -*- mode: Bluespec; -*-
module way_a_row_loss_4_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  run runningGoneCaseRowTest = runningGone.then(writeRow("r1", "s1"))
    .expect(LossTold and nodes.get("r1").owe == Set() and mbox.copies.forall(c => c.gapTo == 0)
      and bkt.keys.get("s1") == nodes.get("r1").key.get("s1") and bkt.keys.get("s1").num == 3)
  run agedGoneRowCaseRowTest = initRowLoss("rowAgedZero").then(takeover("r2")).then(missingRowGap("r2", "s1"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and ses.get("s1").place == 4 and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // Fault renew-without-compare: the renewal writes the row at 1 with list 5, and from then on the row looks right;
  // r2's copy of 6 names 1, and s1's program, at 1, reads past copies 2 and 3 with no notice.
  run renewWithoutCompareFaultRowTest = renewedRow.then(renewedLater).expect(LossTold)
  // "rowBeganLost": r2 starts at 3, which `began` names; the newest list at or below it, 1, lies below, so the missing
  // row was not lost: rule B raises s1's number to the mailbox's newest (2), and r2's copy of 4 names it.
  run beganLostCaseRowTest = initBegan("rowBeganLost").then(takeover("r2")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and bkt.began == (1, 3) and mbox.copies.forall(c => c.gapTo == 0) and copyAt(3).prev == 2)
  // Fault first-list-starts-at-zero: at list 1, r2 starts s1's row at 0 and reads no mailbox, and writes the row on 0.
  // Its copy of C goes on 0 at once and names 0: s1's program, at 0, reads past copies 1 and 2 with no notice.
  run firstListAtZeroFaultRowTest =
    firstLostEnded.then(if (FAULT == "first-list-starts-at-zero") sessRead("s1") else noStep).expect(LossTold)
  run agedPubRefusedCaseRowTest = agedPubCopy.expect(LossTold and copyAt(4).prev == 3)
}
