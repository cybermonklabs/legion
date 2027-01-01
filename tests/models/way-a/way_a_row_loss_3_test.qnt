// -*- mode: Bluespec; -*-
module way_a_row_loss_3_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  run runningGoneCaseRowTest = runningGone.then(writeRow("r1", "s1"))
    .expect(LossTold and OnlyNewOwnerTellsRowLost and nodes.get("r1").owe == Set()
      and mbox.copies.forall(c => c.gapTo == 0)
      and bkt.keys.get("s1") == nodes.get("r1").key.get("s1") and bkt.keys.get("s1").num == 3)
  // Fault running-owner-tells: the refusal owes the missing-row gap, and r1, the owner that ran all along, writes it.
  run runningOwnerTellsFaultRowTest =
    runningGone.then(if (FAULT == "running-owner-tells") missingRowGap("r1", "s1") else noStep)
      .expect(OnlyNewOwnerTellsRowLost)
  run agedGoneRowCaseRowTest = initRowLoss("rowAgedZero").then(takeover("r2")).then(missingRowGap("r2", "s1"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and ses.get("s1").place == 4 and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // ChainIntact's exception on the same order: s1's copy 1 has ended by age, so the gap names no copy before it (0),
  // and nothing that still stood was passed over.
  run restoredGapAloneCaseRowTest = initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(missingRowGap("r2", "s1")).then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false))
    .then(pushAny).then(storeAny)
    .expect(ChainIntact and copyAt(2).gapTo > 0 and copyAt(2).prev == 0 and copyAt(2).alone and copyAt(3).prev == 2)
  // Fault written-back-as-new: r2 takes the list written back as new and writes the row at 0 with no gap; its copy of
  // 2 names none, and s1's program, at 0, reads past copy 1 with no notice.
  run writtenBackAsNewFaultRowTest =
    initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
      .then(if (FAULT == "written-back-as-new") writeRow("r2", "s1").then(publish("A"))
        .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")) else noStep)
      .expect(LossTold)
  run takeoverReadCaseRowTest = lostAfterTakeover.then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
    .expect(NoRepeat and mbox.copies.size() == 1
      and not(nodes.get("r2").owe.contains("s1")) and not(nodes.get("r2").cmp.contains("s1"))
      and nodes.get("r2").role == "standby" and bkt.keys.get("s1") == ZERO)
}
