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
    .expect(LossTold and OnlyNewOwnerTellsRowLost and nodes.get("r1").owe == Set()
      and mbox.copies.forall(c => c.gapTo == 0)
      and bkt.keys.get("s1") == nodes.get("r1").key.get("s1") and bkt.keys.get("s1").num == 3)
  // Fault refusal-clears-by-number: the stored number (0) has reached r1's own, so r1 takes the row as written, and
  // the bucket keeps a row that names no list entry while r1's names list 1. r1 has read the key's revision.
  run refusalClearsFaultRowTest = runningZero.expect(RowTakenNamesOwnList)
  // The aged starts reach the same ends as the traces whose first steps they stand for.
  run agedOlderRowCaseRowTest = initRowLoss("rowAged").then(takeover("r2")).then(missingRowGap("r2", "s1"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // "rowBeganLost": r2 starts at 3, which `began` names; the newest list at or below it, 1, lies below, so the missing
  // row was not lost: rule B raises s1's number to the mailbox's newest (2), and r2's copy of 4 names it.
  run beganLostCaseRowTest = initBegan("rowBeganLost").then(takeover("r2")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and bkt.began == (1, 3) and mbox.copies.forall(c => c.gapTo == 0) and copyAt(3).prev == 2)
  // Fault written-back-as-new: r2 takes the list written back as new and writes the row at 0 with no gap; its copy of
  // 2 names none, and s1's program, at 0, reads past copy 1 with no notice.
  run writtenBackAsNewFaultRowTest =
    initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
      .then(if (FAULT == "written-back-as-new") writeRow("r2", "s1").then(publish("A"))
        .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")) else noStep)
      .expect(LossTold)
  run agedPubRefusedCaseRowTest = agedPubCopy.expect(LossTold and copyAt(4).prev == 3)
}
