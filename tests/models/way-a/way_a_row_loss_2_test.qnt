// -*- mode: Bluespec; -*-
module way_a_row_loss_2_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // Fault adopt-older-row: r1 takes the older row (1), and its copy of 6 names 1: s1's program, at 1, reads past
  // copies 2 and 3 with no notice.
  run adoptOlderRowFaultRowTest = runningRefused.then(laterCopy).expect(LossTold)
  run olderRowCaseRowTest = olderRowGone.then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // r2's first write is for A: rule B raises its number to 1 with A's mark, so r2 passes A, and its row names 1.
  run judgedAfterBCaseRowTest = copyLandsAfterTakeover.then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
    .expect(NoRepeat and mbox.copies.size() == 1 and bkt.keys.get("s1").num == 1
      and not(nodes.get("r2").cmp.contains("s1")))
  run firstListCaseRowTest = firstLostTakeover.then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
    .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .expect(ChainIntact and NoRepeat and mbox.copies.size() == 3 and copyAt(3).prev == 2)
  // Fault adopt-older-row: r1 takes the older row (1), and its copy of 6 names 1: s1's program, at 1, reads past
  // copies 2 and 3 with no notice.
  run agedPubAdoptFaultRowTest = agedPubCopy.expect(LossTold)
  run takeoverReadCaseRowTest = lostAfterTakeover.then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
    .expect(NoRepeat and mbox.copies.size() == 1
      and not(nodes.get("r2").owe.contains("s1")) and not(nodes.get("r2").cmp.contains("s1"))
      and nodes.get("r2").role == "standby" and bkt.keys.get("s1") == ZERO)
  // Fault gap-hides-copy: the tail read and the gap take the mark from the newest entry alone, and r1 copies A again.
  run gapHidesCopyFaultRowTest =
    gapHidesState.then(if (FAULT == "gap-hides-copy") pushAny.then(storeAny) else noStep).expect(NoRepeat)
}
