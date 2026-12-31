// -*- mode: Bluespec; -*-
module way_a_row_loss_6_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // The same order on the form: r1 keeps the row to be written, and CleanRowStands holds.
  run runningZeroRefusedCaseRowTest = runningZero.expect(CleanRowStands and nodes.get("r1").dirty.contains("s1"))
  // Fault renew-without-compare: the renewal writes the row at 1 with list 5, and from then on the row looks right;
  // r2's copy of 6 names 1, and s1's program, at 1, reads past copies 2 and 3 with no notice.
  run renewWithoutCompareFaultRowTest = renewedRow.then(renewedLater).expect(LossTold)
  // r2's first write is for A: rule B raises its number to 1 with A's mark, so r2 passes A, and its row names 1.
  run judgedAfterBCaseRowTest = copyLandsAfterTakeover.then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
    .expect(NoRepeat and mbox.copies.size() == 1 and bkt.keys.get("s1").num == 1
      and not(nodes.get("r2").cmp.contains("s1")))
  run firstListEndedCaseRowTest = firstLostEnded.then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny)
    .then(storeAny).then(sessRead("s1")).expect(LossTold and copyAt(3).prev == 2)
  // Fault gap-hides-copy: the tail read and the gap take the mark from the newest entry alone, and r1 copies A again.
  run gapHidesCopyFaultRowTest =
    gapHidesState.then(if (FAULT == "gap-hides-copy") pushAny.then(storeAny) else noStep).expect(NoRepeat)
}
