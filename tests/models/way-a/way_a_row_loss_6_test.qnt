// -*- mode: Bluespec; -*-
module way_a_row_loss_6_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  run renewedRowCaseRowTest = renewedRow.then(renewedLater)
    .expect(LossTold and bkt.keys.get("s1").e == 5 and copyAt(4).prev == 3)
  // Fault renew-without-compare: the renewal writes the row at 1 with list 5, and from then on the row looks right;
  // r2's copy of 6 names 1, and s1's program, at 1, reads past copies 2 and 3 with no notice.
  run renewWithoutCompareFaultRowTest = renewedRow.then(renewedLater).expect(LossTold)
  // ChainIntact's exception on the same order: s1's copy 1 has ended by age, so the gap names no copy before it (0),
  // and nothing that still stood was passed over.
  run restoredGapAloneCaseRowTest = initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(missingRowGap("r2", "s1")).then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false))
    .then(pushAny).then(storeAny)
    .expect(ChainIntact and copyAt(2).gapTo > 0 and copyAt(2).prev == 0 and copyAt(2).alone and copyAt(3).prev == 2)
  run rowLostAgedCaseRowTest = agedWhileSent
    .expect(NoRepeat and mbox.copies.size() == 4 and copyAt(4).gapTo > 0 and copyAt(4).prev == 3
      and nodes.get("r2").pend.get("s1").st == "idle" and nodes.get("r2").sc.get("s1") == 5)
  // Fault row-lost-keeps-mark: the gap leaves r2's mark below A, and r2 copies A again.
  run rowLostKeepsMarkGoneFaultRowTest =
    goneWhileSent.then(if (FAULT == "row-lost-keeps-mark") pushAny.then(storeAny) else noStep).expect(NoRepeat)
  run rowLostKeepsMarkAgedFaultRowTest =
    agedWhileSent.then(if (FAULT == "row-lost-keeps-mark") pushAny.then(storeAny) else noStep).expect(NoRepeat)
}
